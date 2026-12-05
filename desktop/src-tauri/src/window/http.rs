// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! HTTP/1.1 on a connection to the local socket: the requests that the
//! window sends and the responses it reads.

use std::io::{self, BufRead, Read, Write};

/// The longest response head that the window reads.
const MAX_HEAD_SIZE: u64 = 64 << 10;
/// The most headers that a response head may hold.
const MAX_HEADERS: usize = 128;
/// The longest line of a chunked body that is not data.
const MAX_CHUNK_LINE: u64 = 4 << 10;

/// The status and headers of a response.
pub(super) struct Head {
    pub(super) status: u16,
    pub(super) headers: Vec<(String, Vec<u8>)>,
}

impl Head {
    /// Returns the value of the first header called name.
    pub(super) fn header(&self, name: &str) -> Option<&[u8]> {
        self.headers
            .iter()
            .find(|(header, _)| header.eq_ignore_ascii_case(name))
            .map(|(_, value)| value.as_slice())
    }
}

/// The body of a response, which ends where the response ends.
pub(super) enum Body<R> {
    /// A body of the length that the head gives.
    Length(io::Take<R>),
    /// A body that ends when the server closes the connection.
    UntilClose(R),
    Chunked(Chunked<R>),
}

/// A body in the chunked transfer coding.
pub(super) struct Chunked<R> {
    reader: R,
    /// What is left of the current chunk.
    left: u64,
    done: bool,
}

/// Writes a request for target, a path with its query, with headers and
/// body. With close, the server closes the connection after its response;
/// without, the connection can carry another request.
///
/// The caller passes valid header names and values, such as those of the
/// `http` crate.
pub(super) fn write_request(
    out: &mut impl Write,
    method: &str,
    target: &str,
    headers: &[(&str, &[u8])],
    body: &[u8],
    close: bool,
) -> io::Result<()> {
    let mut head = format!("{method} {target} HTTP/1.1\r\nHost: localhost\r\n").into_bytes();
    if close {
        head.extend_from_slice(b"Connection: close\r\n");
    }
    for (name, value) in headers {
        head.extend_from_slice(name.as_bytes());
        head.extend_from_slice(b": ");
        head.extend_from_slice(value);
        head.extend_from_slice(b"\r\n");
    }
    if !body.is_empty() || matches!(method, "POST" | "PUT" | "PATCH") {
        head.extend_from_slice(format!("Content-Length: {}\r\n", body.len()).as_bytes());
    }
    head.extend_from_slice(b"\r\n");
    out.write_all(&head)?;
    out.write_all(body)?;
    out.flush()
}

/// Reads the head of the final response, past any informational one.
pub(super) fn read_head(reader: &mut impl BufRead) -> io::Result<Head> {
    loop {
        let raw = read_raw_head(reader)?;
        let mut headers = [httparse::EMPTY_HEADER; MAX_HEADERS];
        let mut response = httparse::Response::new(&mut headers);
        if response.parse(&raw).map_err(invalid)?.is_partial() {
            return Err(invalid("incomplete response head"));
        }
        let status = response.code.unwrap_or_default();
        if (100..200).contains(&status) && status != 101 {
            continue;
        }
        let headers = response
            .headers
            .iter()
            .map(|header| (header.name.to_owned(), header.value.to_vec()))
            .collect();
        return Ok(Head { status, headers });
    }
}

/// Returns the body of the response with head, an answer to method.
pub(super) fn body<R: BufRead>(reader: R, head: &Head, method: &str) -> io::Result<Body<R>> {
    if method == "HEAD" || matches!(head.status, 100..=199 | 204 | 304) {
        return Ok(Body::Length(reader.take(0)));
    }
    if let Some(coding) = head.header("transfer-encoding") {
        let coding = String::from_utf8_lossy(coding);
        let last = coding.rsplit(',').next().unwrap_or_default().trim();
        if !last.eq_ignore_ascii_case("chunked") {
            return Err(invalid(format!("unsupported transfer coding {coding}")));
        }
        return Ok(Body::Chunked(Chunked {
            reader,
            left: 0,
            done: false,
        }));
    }
    let Some(length) = head.header("content-length") else {
        return Ok(Body::UntilClose(reader));
    };
    let length = std::str::from_utf8(length)
        .ok()
        .and_then(|length| length.trim().parse().ok())
        .ok_or_else(|| invalid("invalid Content-Length"))?;
    Ok(Body::Length(reader.take(length)))
}

/// Reads the whole body into memory, and fails when it holds more than
/// limit bytes.
pub(super) fn read_limited(body: impl Read, limit: u64) -> io::Result<Vec<u8>> {
    let mut data = Vec::new();
    body.take(limit + 1).read_to_end(&mut data)?;
    if data.len() as u64 > limit {
        return Err(invalid(format!(
            "the response is larger than {limit} bytes"
        )));
    }
    Ok(data)
}

impl<R: BufRead> Read for Body<R> {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        match self {
            Self::Length(body) => {
                let read = body.read(buf)?;
                // A connection that closes early cuts the body short.
                if read == 0 && !buf.is_empty() && body.limit() > 0 {
                    return Err(io::ErrorKind::UnexpectedEof.into());
                }
                Ok(read)
            }
            Self::UntilClose(body) => body.read(buf),
            Self::Chunked(body) => body.read(buf),
        }
    }
}

impl<R: BufRead> Read for Chunked<R> {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        if self.done || buf.is_empty() {
            return Ok(0);
        }
        if self.left == 0 {
            let line = self.line()?;
            let size = line.split(';').next().unwrap_or_default().trim();
            self.left = u64::from_str_radix(size, 16)
                .map_err(|_| invalid(format!("invalid chunk size {size:?}")))?;
            if self.left == 0 {
                // The trailer section ends with an empty line.
                while !self.line()?.is_empty() {}
                self.done = true;
                return Ok(0);
            }
        }
        let max = usize::try_from(self.left).map_or(buf.len(), |left| left.min(buf.len()));
        let read = self.reader.read(&mut buf[..max])?;
        if read == 0 {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        self.left -= read as u64;
        if self.left == 0 && !self.line()?.is_empty() {
            return Err(invalid("a chunk is longer than its size"));
        }
        Ok(read)
    }
}

impl<R: BufRead> Chunked<R> {
    /// Reads a line of the coding, without its end.
    fn line(&mut self) -> io::Result<String> {
        let mut line = Vec::new();
        Read::by_ref(&mut self.reader)
            .take(MAX_CHUNK_LINE)
            .read_until(b'\n', &mut line)?;
        if line.pop() != Some(b'\n') {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        if line.last() == Some(&b'\r') {
            line.pop();
        }
        String::from_utf8(line).map_err(invalid)
    }
}

/// Reads a response head up to the empty line that ends it.
fn read_raw_head(reader: &mut impl BufRead) -> io::Result<Vec<u8>> {
    let mut raw = Vec::new();
    loop {
        let left = MAX_HEAD_SIZE.saturating_sub(raw.len() as u64);
        if left == 0 {
            return Err(invalid("the response head is too large"));
        }
        if Read::by_ref(reader)
            .take(left)
            .read_until(b'\n', &mut raw)?
            == 0
        {
            return Err(io::Error::new(
                io::ErrorKind::UnexpectedEof,
                "the server closed the connection",
            ));
        }
        if raw.ends_with(b"\r\n\r\n") {
            return Ok(raw);
        }
    }
}

fn invalid(err: impl Into<Box<dyn std::error::Error + Send + Sync>>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, err)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn body_ends_where_the_response_ends() {
        let mut reader: &[u8] =
            b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5;x=y\r\nhello\r\n6\r\n world\r\n0\r\nTrailer: 1\r\n\r\nnext";

        let head = read_head(&mut reader).unwrap();
        let mut data = String::new();
        body(&mut reader, &head, "GET")
            .unwrap()
            .read_to_string(&mut data)
            .unwrap();

        assert_eq!(data, "hello world");
        assert_eq!(reader, b"next");

        let mut reader: &[u8] =
            b"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 201 Created\r\nContent-Length: 2\r\n\r\nokmore";
        let head = read_head(&mut reader).unwrap();
        let data = read_limited(body(&mut reader, &head, "POST").unwrap(), 2).unwrap();
        assert_eq!((head.status, data.as_slice()), (201, b"ok".as_slice()));
        assert_eq!(reader, b"more");

        let mut reader: &[u8] = b"HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabc";
        let head = read_head(&mut reader).unwrap();
        assert!(read_limited(body(&mut reader, &head, "GET").unwrap(), 2).is_err());

        // A body cut short by the connection is an error, not a short body.
        for short in [
            b"HTTP/1.1 200 OK\r\nContent-Length: 8\r\n\r\nshort".as_slice(),
            b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n8\r\nshort".as_slice(),
        ] {
            let mut reader = short;
            let head = read_head(&mut reader).unwrap();
            let err = read_limited(body(&mut reader, &head, "GET").unwrap(), 64).unwrap_err();
            assert_eq!(err.kind(), io::ErrorKind::UnexpectedEof);
        }
    }
}
