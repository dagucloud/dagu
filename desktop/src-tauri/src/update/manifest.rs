// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The signed manifest of a release on the updater feed (RFC 033 §Updates).
//!
//! The manifest is the updater's `latest.json` with the channels the release
//! belongs to and each payload's SHA-256:
//!
//! ```text
//! {"version": "2.26.0", "channels": ["stable", "preview"],
//!  "platforms": {"windows-x86_64": {"url": "...", "signature": "...", "sha256": "..."}}}
//! ```
//!
//! Its signature, in `latest.json.sig`, is made with the updater key and
//! encoded as the updater encodes a payload's signature: the minisign
//! signature file in base64.

use std::collections::HashMap;
use std::io::{ErrorKind, Read};

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use minisign_verify::{PublicKey, Signature};
use semver::Version;
use serde::Deserialize;
use sha2::{Digest, Sha256};

/// How much of a payload its hash reads at a time.
const READ_SIZE: usize = 64 << 10;

/// A release that the app may install.
#[derive(Debug)]
pub(super) struct Release {
    /// The manifest, which the updater reads the payload's address and
    /// signature from.
    pub(super) manifest: serde_json::Value,
    /// The SHA-256 of the payload for the target, in lowercase hex.
    sha256: String,
}

#[derive(Deserialize)]
struct Manifest {
    version: Version,
    channels: Vec<String>,
    platforms: HashMap<String, Platform>,
}

#[derive(Deserialize)]
struct Platform {
    sha256: String,
}

/// Returns the release that data, a manifest signed with signature, offers
/// to an app of version current on channel and target, or None when it
/// offers no newer version. It fails unless public_key signed data, the
/// release belongs to channel, and it has a payload for target.
///
/// public_key and signature are encoded as the updater encodes them: the
/// minisign files in base64.
pub(super) fn verify(
    data: &[u8],
    signature: &str,
    public_key: &str,
    channel: &str,
    target: &str,
    current: &Version,
) -> Result<Option<Release>, String> {
    let public_key = decode(public_key)
        .and_then(|text| PublicKey::decode(&text).map_err(|err| err.to_string()))
        .map_err(|err| format!("The updater key is invalid: {err}"))?;
    let signature = decode(signature.trim())
        .and_then(|text| Signature::decode(&text).map_err(|err| err.to_string()))
        .map_err(|err| format!("The update's signature is invalid: {err}"))?;
    public_key
        .verify(data, &signature, false)
        .map_err(|err| format!("The update's signature does not match: {err}"))?;
    let invalid = |err: serde_json::Error| format!("The update's manifest is invalid: {err}");
    let value: serde_json::Value = serde_json::from_slice(data).map_err(invalid)?;
    let manifest = Manifest::deserialize(&value).map_err(invalid)?;
    if !manifest.channels.iter().any(|named| named == channel) {
        return Err(format!("The update is not on the {channel} channel."));
    }
    if manifest.version <= *current {
        return Ok(None);
    }
    let platform = manifest
        .platforms
        .get(target)
        .ok_or_else(|| format!("The update has nothing for {target}."))?;
    Ok(Some(Release {
        manifest: value,
        sha256: platform.sha256.to_ascii_lowercase(),
    }))
}

impl Release {
    /// Reports whether payload reads as the one the manifest names for the
    /// target.
    pub(super) fn holds(&self, mut payload: impl Read) -> bool {
        let mut digest = Sha256::new();
        let mut buffer = vec![0; READ_SIZE];
        loop {
            match payload.read(&mut buffer) {
                Ok(0) => break,
                Ok(read) => digest.update(&buffer[..read]),
                Err(err) if err.kind() == ErrorKind::Interrupted => {}
                Err(_) => return false,
            }
        }
        hex(&digest.finalize()) == self.sha256
    }
}

fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|byte| format!("{byte:02x}")).collect()
}

fn decode(base64: &str) -> Result<String, String> {
    let bytes = STANDARD.decode(base64).map_err(|err| err.to_string())?;
    String::from_utf8(bytes).map_err(|err| err.to_string())
}

#[cfg(test)]
pub(super) mod testing {
    use super::*;

    /// The algorithm of the release key, which the app's verifier supports.
    const KEY_ALGORITHM: minisign::KeyAlgorithm = minisign::KeyAlgorithm::Ed25519;

    /// A key that signs manifests, as the release job does.
    pub(crate) struct Signer(minisign::KeyPair);

    impl Signer {
        pub(crate) fn new() -> Self {
            Self(minisign::KeyPair::generate_unencrypted_keypair(KEY_ALGORITHM).unwrap())
        }

        /// The public key, encoded as the app pins it.
        pub(crate) fn public_key(&self) -> String {
            STANDARD.encode(self.0.pk.to_box().unwrap().to_string())
        }

        /// Returns the signature of data, encoded as the feed holds it.
        pub(crate) fn sign(&self, data: &[u8]) -> String {
            let signature = minisign::sign(None, &self.0.sk, data, None, None).unwrap();
            STANDARD.encode(signature.to_string())
        }
    }

    pub(crate) fn sha256(data: &[u8]) -> String {
        hex(&Sha256::digest(data))
    }

    /// Returns the release of version whose payload is payload.
    pub(crate) fn release(version: &str, payload: &[u8]) -> Release {
        Release {
            manifest: serde_json::json!({ "version": version }),
            sha256: sha256(payload),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::testing::{Signer, sha256};
    use super::*;

    const TARGET: &str = "windows-x86_64";
    const PAYLOAD: &[u8] = b"installer";

    fn manifest(version: &str, channels: &[&str]) -> Vec<u8> {
        serde_json::to_vec(&serde_json::json!({
            "version": version,
            "channels": channels,
            "platforms": {TARGET: {
                "url": "https://example.com/installer.exe",
                "signature": "payload-signature",
                "sha256": sha256(PAYLOAD).to_ascii_uppercase(),
            }},
        }))
        .unwrap()
    }

    fn check(signer: &Signer, data: &[u8], signature: &str) -> Result<Option<Release>, String> {
        let current = Version::new(2, 25, 0);
        verify(
            data,
            signature,
            &signer.public_key(),
            "stable",
            TARGET,
            &current,
        )
    }

    #[test]
    fn verify_offers_a_newer_release_on_the_channel() {
        let signer = Signer::new();
        let data = manifest("2.26.0", &["stable", "preview"]);

        let release = check(&signer, &data, &signer.sign(&data)).unwrap().unwrap();

        assert_eq!(release.manifest["version"], "2.26.0");
        assert_eq!(
            release.manifest["platforms"][TARGET]["url"],
            "https://example.com/installer.exe"
        );
        assert!(release.holds(PAYLOAD));
        assert!(!release.holds(&b"another installer"[..]));
    }

    #[test]
    fn verify_offers_no_release_that_is_not_newer() {
        let signer = Signer::new();
        for version in ["2.25.0", "2.24.9"] {
            let data = manifest(version, &["stable"]);
            assert!(
                check(&signer, &data, &signer.sign(&data))
                    .unwrap()
                    .is_none(),
                "{version}"
            );
        }
    }

    // A manifest signed with another key, changed after signing, or for
    // another channel or target is refused, so a feed cannot move an app
    // to a release that the key did not offer it.
    #[test]
    fn verify_refuses_what_the_key_did_not_offer() {
        let signer = Signer::new();
        let data = manifest("2.26.0", &["stable"]);
        let signature = signer.sign(&data);

        assert!(check(&signer, &data, &Signer::new().sign(&data)).is_err());
        let changed = manifest("2.27.0", &["stable"]);
        assert!(check(&signer, &changed, &signature).is_err());
        let preview = manifest("2.26.0", &["preview"]);
        let err = check(&signer, &preview, &signer.sign(&preview)).unwrap_err();
        assert!(err.contains("stable channel"), "{err}");
        let current = Version::new(2, 25, 0);
        let err = verify(
            &data,
            &signature,
            &signer.public_key(),
            "stable",
            "linux-aarch64",
            &current,
        )
        .unwrap_err();
        assert!(err.contains("linux-aarch64"), "{err}");
    }
}
