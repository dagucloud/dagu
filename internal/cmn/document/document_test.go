// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package document_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/document"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/japanese"
)

// pdf builds a one-page-per-entry PDF; an entry is the text drawn on its
// page, and an empty entry leaves the page blank, as a scan is.
func pdf(t *testing.T, pages ...string) []byte {
	t.Helper()
	var objects []string
	kids := make([]string, 0, len(pages))
	for i, text := range pages {
		pageObj := 4 + 2*i
		kids = append(kids, fmt.Sprintf("%d 0 R", pageObj))
		content := ""
		if text != "" {
			content = fmt.Sprintf("BT /F1 18 Tf 72 720 Td (%s) Tj ET", text)
		}
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", pageObj+1),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		)
	}
	objects = append([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}, objects...)
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, object := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestReadPDFTextAndScannedPages(t *testing.T) {
	t.Parallel()

	file, err := document.Read(context.Background(), write(t, "invoice.pdf", pdf(t, "Invoice number 12345 total 9800 yen", "")))
	require.NoError(t, err)
	assert.Equal(t, "invoice.pdf", file.Name)
	require.Len(t, file.Pages, 2)
	assert.Contains(t, file.Pages[0].Text, "Invoice number 12345")
	assert.Nil(t, file.Pages[0].Image)
	require.NotNil(t, file.Pages[1].Image, "a page without text is given as an image")
	assert.Equal(t, "image/png", file.Pages[1].Image.MediaType)
	config, err := png.DecodeConfig(bytes.NewReader(file.Pages[1].Image.Data))
	require.NoError(t, err)
	assert.Equal(t, 1568, max(config.Width, config.Height), "the page is rendered at the long edge a model takes")
	assert.Len(t, file.Images(), 1)
}

func TestReadImageScalesDown(t *testing.T) {
	t.Parallel()

	// A wide strip keeps the pixels to scale few under the race detector.
	large := image.NewRGBA(image.Rect(0, 0, 2000, 250))
	for x := range 2000 {
		large.Set(x, 0, color.RGBA{R: 255, A: 255})
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, large))

	file, err := document.Read(context.Background(), write(t, "photo.png", buf.Bytes()))
	require.NoError(t, err)
	require.NotNil(t, file.Image)
	config, err := png.DecodeConfig(bytes.NewReader(file.Image.Data))
	require.NoError(t, err)
	assert.Equal(t, [2]int{1568, 196}, [2]int{config.Width, config.Height})
	assert.Empty(t, file.Text)
}

func TestReadImageThatFitsIsKept(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 10, 10))))

	file, err := document.Read(context.Background(), write(t, "icon.png", buf.Bytes()))
	require.NoError(t, err)
	require.NotNil(t, file.Image)
	assert.Equal(t, buf.Bytes(), file.Image.Data)
	assert.Equal(t, "image/png", file.Image.MediaType)
}

func TestReadWord(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	book := zip.NewWriter(&buf)
	part, err := book.Create("word/document.xml")
	require.NoError(t, err)
	_, err = part.Write([]byte(`<w:document xmlns:w="w"><w:body>` +
		`<w:p><w:r><w:t>Rules of</w:t></w:r><w:r><w:t xml:space="preserve"> payment</w:t></w:r></w:p>` +
		`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Item</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Amount</w:t></w:r></w:p></w:tc></w:tr></w:tbl>` +
		`</w:body></w:document>`))
	require.NoError(t, err)
	require.NoError(t, book.Close())

	file, err := document.Read(context.Background(), write(t, "rules.docx", buf.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, "Rules of payment\nItem\tAmount\n", file.Text)
}

func TestReadWordNestedTable(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	book := zip.NewWriter(&buf)
	part, err := book.Create("word/document.xml")
	require.NoError(t, err)
	_, err = part.Write([]byte(`<w:document xmlns:w="w"><w:body>` +
		`<w:tbl><w:tr>` +
		`<w:tc><w:p><w:r><w:t>OuterLeft</w:t></w:r></w:p></w:tc>` +
		`<w:tc>` +
		`<w:p><w:r><w:t>Before</w:t></w:r></w:p>` +
		`<w:tbl>` +
		`<w:tr><w:tc><w:p><w:r><w:t>InnerA</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>InnerB</w:t></w:r></w:p></w:tc></w:tr>` +
		`<w:tr><w:tc><w:p><w:r><w:t>InnerC</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>InnerD</w:t></w:r></w:p></w:tc></w:tr>` +
		`</w:tbl>` +
		`<w:p><w:r><w:t>After</w:t></w:r></w:p>` +
		`</w:tc>` +
		`<w:tc><w:p><w:r><w:t>OuterRight</w:t></w:r></w:p></w:tc>` +
		`</w:tr></w:tbl>` +
		`<w:p><w:r><w:t>Tail</w:t></w:r></w:p>` +
		`</w:body></w:document>`))
	require.NoError(t, err)
	require.NoError(t, book.Close())

	file, err := document.Read(context.Background(), write(t, "nested.docx", buf.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, "OuterLeft\tBefore InnerA InnerB InnerC InnerD After\tOuterRight\nTail\n", file.Text)
}

func TestReadWordParagraphContent(t *testing.T) {
	t.Parallel()

	// Word writes a text box twice: for itself, and in a Fallback for its
	// older versions.
	textBox := func(paragraphs string) string {
		return `<w:r><mc:AlternateContent>` +
			`<mc:Choice Requires="wps"><w:drawing><wps:txbx><w:txbxContent>` + paragraphs + `</w:txbxContent></wps:txbx></w:drawing></mc:Choice>` +
			`<mc:Fallback><w:pict><v:textbox><w:txbxContent>` + paragraphs + `</w:txbxContent></v:textbox></w:pict></mc:Fallback>` +
			`</mc:AlternateContent></w:r>`
	}
	// An emoji has its text only in the Fallback.
	const emoji = `<w:r><mc:AlternateContent>` +
		`<mc:Choice Requires="w16se"><w16se:symEx w16se:font="Segoe UI Emoji" w16se:char="1F60A"/></mc:Choice>` +
		`<mc:Fallback><w:t>😊</w:t></mc:Fallback></mc:AlternateContent></w:r>`
	const tabStops = `<w:pPr><w:tabs><w:tab w:val="left" w:pos="720"/><w:tab w:val="right" w:pos="9026"/></w:tabs></w:pPr>`

	tests := []struct {
		name, body, want string
	}{
		{
			"tab stops",
			`<w:p>` + tabStops + `<w:r><w:t>Total</w:t></w:r><w:r><w:tab/><w:t>120</w:t></w:r></w:p>`,
			"Total\t120\n",
		},
		{
			"tab stops in a cell",
			`<w:tbl><w:tr><w:tc><w:p>` + tabStops + `<w:r><w:t>Item</w:t></w:r></w:p></w:tc>` +
				`<w:tc><w:p>` + tabStops + `<w:r><w:t>Amount</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`,
			"Item\tAmount\n",
		},
		{
			"non-breaking hyphen",
			`<w:p><w:r><w:t>Call 555</w:t></w:r><w:r><w:noBreakHyphen/><w:t>0134</w:t></w:r></w:p>`,
			"Call 555-0134\n",
		},
		{
			"non-breaking hyphen in a Choice",
			`<w:p><w:r><w:t>A</w:t></w:r><w:r><mc:AlternateContent><mc:Choice Requires="w14"><w:noBreakHyphen/></mc:Choice>` +
				`<mc:Fallback><w:t>-</w:t></mc:Fallback></mc:AlternateContent></w:r><w:r><w:t>B</w:t></w:r></w:p>`,
			"A-B\n",
		},
		{
			"text box",
			`<w:p><w:r><w:t>Invoice</w:t></w:r>` + textBox(`<w:p><w:r><w:t>PAID</w:t></w:r></w:p><w:p><w:r><w:t>May 2</w:t></w:r></w:p>`) +
				`<w:r><w:t xml:space="preserve"> 1042</w:t></w:r></w:p>`,
			"PAID\nMay 2\nInvoice 1042\n",
		},
		{
			"emoji",
			`<w:p><w:r><w:t>Thanks </w:t></w:r>` + emoji + `<w:r><w:t>!</w:t></w:r></w:p>`,
			"Thanks 😊!\n",
		},
		{
			"emoji in a text box",
			`<w:p><w:r><w:t>Invoice</w:t></w:r>` + textBox(`<w:p><w:r><w:t>PAID </w:t></w:r>`+emoji+`</w:p>`) + `</w:p>`,
			"PAID 😊\nInvoice\n",
		},
		{
			"text box with only an emoji",
			`<w:p><w:r><w:t>Invoice</w:t></w:r>` + textBox(`<w:p>`+emoji+`</w:p>`) + `</w:p>`,
			"😊\nInvoice\n",
		},
		{
			"text box in a cell",
			`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Item</w:t></w:r>` + textBox(`<w:p><w:r><w:t>New</w:t></w:r></w:p>`) + `</w:p></w:tc>` +
				`<w:tc><w:p><w:r><w:t>Amount</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`,
			"New Item\tAmount\n",
		},
		{
			"table in a text box",
			`<w:p><w:r><w:t>Invoice</w:t></w:r>` + textBox(`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Due</w:t></w:r></w:p></w:tc>`+
				`<w:tc><w:p><w:r><w:t>May 2</w:t></w:r></w:p></w:tc></w:tr></w:tbl><w:p/>`) + `</w:p>`,
			"Due\tMay 2\n\nInvoice\n",
		},
		{
			"text box in a text box",
			`<w:p><w:r><w:t>Invoice</w:t></w:r>` + textBox(`<w:p><w:r><w:t>Outer</w:t></w:r>`+textBox(`<w:p><w:r><w:t>Inner</w:t></w:r></w:p>`)+`</w:p>`) + `</w:p>`,
			"Inner\nOuter\nInvoice\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			book := zip.NewWriter(&buf)
			part, err := book.Create("word/document.xml")
			require.NoError(t, err)
			_, err = part.Write([]byte(`<w:document xmlns:w="w" xmlns:mc="mc" xmlns:wps="wps" xmlns:w16se="w16se" xmlns:v="v"><w:body>` + tt.body + `</w:body></w:document>`))
			require.NoError(t, err)
			require.NoError(t, book.Close())

			file, err := document.Read(context.Background(), write(t, "content.docx", buf.Bytes()))
			require.NoError(t, err)
			assert.Equal(t, tt.want, file.Text)
		})
	}
}

// A small file can nest tables thousands of levels deep around a large
// text. Reading it must take work in proportion to the file, not to its
// text times its depth. The bytes it allocates measure that work, while the
// time it takes depends on the machine and the race detector.
func TestReadWordDeepNestedTable(t *testing.T) {
	// Not parallel: allocations of other tests would count as its own.
	const depth = 2_000
	text := strings.Repeat("x", 1<<20)
	var doc strings.Builder
	doc.WriteString(`<w:document xmlns:w="w"><w:body>`)
	doc.WriteString(strings.Repeat(`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>y</w:t></w:r></w:p>`, depth))
	doc.WriteString(`<w:p><w:r><w:t>` + text + `</w:t></w:r></w:p>`)
	doc.WriteString(strings.Repeat(`</w:tc></w:tr></w:tbl>`, depth))
	doc.WriteString(`</w:body></w:document>`)
	var buf bytes.Buffer
	book := zip.NewWriter(&buf)
	part, err := book.Create("word/document.xml")
	require.NoError(t, err)
	_, err = part.Write([]byte(doc.String()))
	require.NoError(t, err)
	require.NoError(t, book.Close())
	path := write(t, "deep.docx", buf.Bytes())

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	file, err := document.Read(context.Background(), path)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	want := strings.Repeat("y ", depth) + text + "\n"
	assert.True(t, file.Text == want, "read %d bytes of text, want %d", len(file.Text), len(want))
	// A read allocates a few copies of the document. Copying the text once
	// per level would allocate about depth copies of it.
	allocated := after.TotalAlloc - before.TotalAlloc
	assert.Less(t, allocated, uint64(64*doc.Len()), "reading allocated %d bytes for a %d-byte document", allocated, doc.Len())
}

func TestReadWorkbook(t *testing.T) {
	t.Parallel()

	book := excelize.NewFile()
	require.NoError(t, book.SetSheetName("Sheet1", "Orders"))
	require.NoError(t, book.SetSheetRow("Orders", "A1", &[]any{"order", "amount"}))
	require.NoError(t, book.SetSheetRow("Orders", "A2", &[]any{"A-1", 9800}))
	var buf bytes.Buffer
	require.NoError(t, book.Write(&buf))

	file, err := document.Read(context.Background(), write(t, "orders.xlsx", buf.Bytes()))
	require.NoError(t, err)
	assert.Equal(t, "# Orders\norder\tamount\nA-1\t9800\n\n", file.Text)
}

func TestReadTextInShiftJIS(t *testing.T) {
	t.Parallel()

	encoded, err := japanese.ShiftJIS.NewEncoder().Bytes([]byte("請求書\n"))
	require.NoError(t, err)

	file, err := document.Read(context.Background(), write(t, "memo.txt", encoded))
	require.NoError(t, err)
	assert.Equal(t, "請求書\n", file.Text)

	// A text file in neither encoding fails rather than being given to the
	// model as replacement characters.
	path := write(t, "garbage.txt", []byte("a\x81 b\n"))
	_, err = document.Read(context.Background(), path)
	require.EqualError(t, err, path+": the text file could not be read: not valid UTF-8 or Shift_JIS")
}

func TestReadRefuses(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "data.bin"), []byte{0, 1, 2}, 0o600))

	for _, tc := range []struct {
		name, path, want string
	}{
		{"missing", filepath.Join(dir, "missing.pdf"), "does not exist"},
		{"directory", dir, "is a directory"},
		{"unknown kind", filepath.Join(dir, "data.bin"), "a model reads PDF, Word (.docx), Excel (.xlsx), text, and image files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := document.Read(context.Background(), tc.path)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestReadImageRefusesARasterTooLargeToDecode(t *testing.T) {
	t.Parallel()

	// A PNG whose header names a raster of 30000 by 30000 pixels, with no
	// pixel data behind it: the header alone must stop the decoding.
	var b bytes.Buffer
	b.Write([]byte("\x89PNG\r\n\x1a\n"))
	chunk := func(kind string, body []byte) {
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(len(body)))
		b.Write(length[:])
		data := append([]byte(kind), body...)
		b.Write(data)
		var sum [4]byte
		binary.BigEndian.PutUint32(sum[:], crc32.ChecksumIEEE(data))
		b.Write(sum[:])
	}
	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header[0:], 30000)
	binary.BigEndian.PutUint32(header[4:], 30000)
	header[8], header[9] = 8, 6
	chunk("IHDR", header)
	chunk("IEND", nil)

	_, err := document.Read(context.Background(), write(t, "huge.png", b.Bytes()))
	require.ErrorContains(t, err, "30000 by 30000 pixels; a model takes images of up to 64 million pixels")
}
