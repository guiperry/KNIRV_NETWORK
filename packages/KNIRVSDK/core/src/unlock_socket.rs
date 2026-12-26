//! Isolated unlock process (§4.2 "Isolated unlock", T-701 / U2).
//!
//! A small SDK process listens on a local Unix socket with mode 0600, inside a
//! directory created 0700. The only caller is the KNIRVGATEWAY proxy, which
//! must present the per-session token. Every request runs [`crate::unlock::unlock`],
//! the single decrypt entry (U1), and the reply carries the raw plaintext bytes
//! that `unlock()` returns (owner ruling OQ-522 A). No named fields, and the key
//! bytes never leave this process.
//!
//! Wire format (all integers big-endian):
//!
//! ```text
//! request  = u32 len | frame
//! frame    = "KUN1" | token[32] | op u8 (1 = unlock)
//!            | secret_kind u8 (0 = password, 1 = derived key)
//!            | u32 secret_len | secret | u32 file_len | file
//! response = u32 len | status u8 | payload
//!            status 0 = ok, payload is the raw plaintext
//!            status 1 = refused, payload is a fixed reason string (no key material)
//! ```

use std::io::{Read, Write};
use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::Path;
use std::time::Duration;

use rand::RngCore;

use crate::error::{Error, Result};
use crate::secrets::Secret;
use crate::unlock::unlock;

/// Frame magic and protocol version.
pub const MAGIC: &[u8; 4] = b"KUN1";
/// Per-session token length in bytes.
pub const TOKEN_LEN: usize = 32;
/// The only operation: unlock a file.
pub const OP_UNLOCK: u8 = 1;
/// Secret kind: a password, scrypt runs in the core.
pub const SECRET_PASSWORD: u8 = 0;
/// Secret kind: a scrypt output the host already derived.
pub const SECRET_DERIVED_KEY: u8 = 1;
/// Response status: unlock succeeded, payload is the plaintext.
pub const STATUS_OK: u8 = 0;
/// Response status: request refused, payload is a fixed reason.
pub const STATUS_REFUSED: u8 = 1;
/// Largest accepted request frame (a `.cortex` file plus its secret).
pub const MAX_FRAME: usize = 64 * 1024 * 1024;
const IO_TIMEOUT: Duration = Duration::from_secs(10);

/// One unlock session. The token is 32 bytes from the OS-seeded RNG and lives
/// in memory only; it is not written to disk.
pub struct UnlockSession {
    token: [u8; TOKEN_LEN],
}

impl UnlockSession {
    /// A session with a fresh random token.
    pub fn new() -> Self {
        let mut token = [0u8; TOKEN_LEN];
        rand::thread_rng().fill_bytes(&mut token);
        Self { token }
    }

    /// A session with a token the host supplied (the gateway learns it through
    /// the session handshake, not from this file).
    pub fn from_token(token: [u8; TOKEN_LEN]) -> Self {
        Self { token }
    }

    /// The session token, for the gateway handshake.
    pub fn token(&self) -> &[u8; TOKEN_LEN] {
        &self.token
    }

    /// Answers one request frame and returns the response body (status byte
    /// then payload). Pure: no I/O, so it is tested without a socket.
    pub fn handle(&self, frame: &[u8]) -> Vec<u8> {
        match self.unlock_request(frame) {
            Ok(plain) => respond(STATUS_OK, &plain),
            Err(reason) => respond(STATUS_REFUSED, reason.as_bytes()),
        }
    }

    fn unlock_request(&self, frame: &[u8]) -> std::result::Result<Vec<u8>, &'static str> {
        let mut cur = Cursor { buf: frame, pos: 0 };
        if cur.take(MAGIC.len())? != MAGIC {
            return Err("bad magic");
        }
        // Token is checked before any other field is interpreted.
        if !ct_eq(cur.take(TOKEN_LEN)?, &self.token) {
            return Err("unauthorised");
        }
        if cur.take(1)?[0] != OP_UNLOCK {
            return Err("unknown op");
        }
        let kind = cur.take(1)?[0];
        let secret_len = cur.u32()? as usize;
        let secret_bytes = cur.take(secret_len)?;
        let file_len = cur.u32()? as usize;
        let file = cur.take(file_len)?;
        if cur.pos != frame.len() {
            return Err("trailing bytes");
        }
        let secret = match kind {
            SECRET_PASSWORD => Secret::Password(secret_bytes),
            SECRET_DERIVED_KEY => Secret::DerivedKey(secret_bytes),
            _ => return Err("unknown secret kind"),
        };
        // Generic reason: a wrong secret and a corrupt file look the same to the caller.
        unlock(file, secret).map_err(|_| "unlock failed")
    }
}

impl Default for UnlockSession {
    fn default() -> Self {
        Self::new()
    }
}

/// Binds the unlock socket. The parent directory must be private (0700, created
/// here if missing; refused if group or other can access it). The socket is set
/// to 0600 right after bind, so the 0700 parent covers the brief window.
/// An existing path is never removed: bind fails and the caller decides.
pub fn bind_0600(socket_path: &Path) -> Result<UnixListener> {
    let parent = socket_path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .ok_or_else(|| Error::Crypto("unlock socket path has no parent directory".into()))?;
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(parent)
        .map_err(io_err)?;
    let mode = std::fs::metadata(parent)
        .map_err(io_err)?
        .permissions()
        .mode();
    if mode & 0o077 != 0 {
        return Err(Error::Crypto(format!(
            "unlock socket directory {} is accessible to group or others (mode {:o})",
            parent.display(),
            mode & 0o777
        )));
    }
    let listener = UnixListener::bind(socket_path).map_err(io_err)?;
    std::fs::set_permissions(socket_path, std::fs::Permissions::from_mode(0o600))
        .map_err(io_err)?;
    Ok(listener)
}

/// Serves requests on a bound listener, one connection at a time. Each
/// connection carries one request and gets one response.
pub fn serve(listener: &UnixListener, session: &UnlockSession) {
    for conn in listener.incoming() {
        if let Ok(mut stream) = conn {
            let _ = serve_one(&mut stream, session);
        }
    }
}

/// Binds the socket at `socket_path` and serves it forever.
pub fn bind_and_serve(socket_path: &Path, session: &UnlockSession) -> Result<()> {
    let listener = bind_0600(socket_path)?;
    serve(&listener, session);
    Ok(())
}

fn serve_one(stream: &mut UnixStream, session: &UnlockSession) -> std::io::Result<()> {
    stream.set_read_timeout(Some(IO_TIMEOUT))?;
    stream.set_write_timeout(Some(IO_TIMEOUT))?;
    let mut len = [0u8; 4];
    stream.read_exact(&mut len)?;
    let n = u32::from_be_bytes(len) as usize;
    let body = if n > MAX_FRAME {
        respond(STATUS_REFUSED, b"frame too large")
    } else {
        let mut frame = vec![0u8; n];
        stream.read_exact(&mut frame)?;
        session.handle(&frame)
    };
    write_frame(stream, &body)
}

fn write_frame(stream: &mut UnixStream, body: &[u8]) -> std::io::Result<()> {
    stream.write_all(&(body.len() as u32).to_be_bytes())?;
    stream.write_all(body)?;
    stream.flush()
}

fn respond(status: u8, payload: &[u8]) -> Vec<u8> {
    let mut body = Vec::with_capacity(1 + payload.len());
    body.push(status);
    body.extend_from_slice(payload);
    body
}

fn ct_eq(a: &[u8], b: &[u8]) -> bool {
    a.len() == b.len() && a.iter().zip(b).fold(0u8, |acc, (x, y)| acc | (x ^ y)) == 0
}

fn io_err(e: std::io::Error) -> Error {
    Error::Crypto(format!("unlock socket: {e}"))
}

struct Cursor<'a> {
    buf: &'a [u8],
    pos: usize,
}

impl<'a> Cursor<'a> {
    fn take(&mut self, n: usize) -> std::result::Result<&'a [u8], &'static str> {
        let end = self.pos.checked_add(n).ok_or("truncated frame")?;
        if end > self.buf.len() {
            return Err("truncated frame");
        }
        let out = &self.buf[self.pos..end];
        self.pos = end;
        Ok(out)
    }

    fn u32(&mut self) -> std::result::Result<u32, &'static str> {
        let b = self.take(4)?;
        Ok(u32::from_be_bytes([b[0], b[1], b[2], b[3]]))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const TOKEN: [u8; TOKEN_LEN] = [7u8; TOKEN_LEN];

    fn frame(token: &[u8], kind: u8, secret: &[u8], file: &[u8]) -> Vec<u8> {
        let mut f = Vec::new();
        f.extend_from_slice(MAGIC);
        f.extend_from_slice(token);
        f.push(OP_UNLOCK);
        f.push(kind);
        f.extend_from_slice(&(secret.len() as u32).to_be_bytes());
        f.extend_from_slice(secret);
        f.extend_from_slice(&(file.len() as u32).to_be_bytes());
        f.extend_from_slice(file);
        f
    }

    fn status(body: &[u8]) -> u8 {
        body[0]
    }

    #[test]
    fn wrong_token_is_refused_before_anything_else() {
        let s = UnlockSession::from_token(TOKEN);
        let body = s.handle(&frame(&[8u8; TOKEN_LEN], SECRET_PASSWORD, b"pw", b"x"));
        assert_eq!(status(&body), STATUS_REFUSED);
        assert_eq!(&body[1..], b"unauthorised");
    }

    #[test]
    fn no_token_gets_nothing() {
        let s = UnlockSession::from_token(TOKEN);
        let body = s.handle(b"KUN1");
        assert_eq!(status(&body), STATUS_REFUSED);
    }

    #[test]
    fn bad_magic_and_trailing_bytes_are_refused() {
        let s = UnlockSession::from_token(TOKEN);
        let mut bad = frame(&TOKEN, SECRET_PASSWORD, b"pw", b"x");
        bad[0] = b'X';
        assert_eq!(&s.handle(&bad)[1..], b"bad magic");
        let mut extra = frame(&TOKEN, SECRET_PASSWORD, b"pw", b"x");
        extra.push(0);
        assert_eq!(&s.handle(&extra)[1..], b"trailing bytes");
    }

    #[test]
    fn unknown_secret_kind_is_refused() {
        let s = UnlockSession::from_token(TOKEN);
        let body = s.handle(&frame(&TOKEN, 9, b"pw", b"x"));
        assert_eq!(&body[1..], b"unknown secret kind");
    }

    #[test]
    fn failed_unlock_returns_no_plaintext() {
        let s = UnlockSession::from_token(TOKEN);
        let body = s.handle(&frame(
            &TOKEN,
            SECRET_PASSWORD,
            b"wrong",
            b"not an envelope",
        ));
        assert_eq!(status(&body), STATUS_REFUSED);
        assert_eq!(&body[1..], b"unlock failed");
    }

    #[test]
    fn truncated_length_is_refused() {
        let s = UnlockSession::from_token(TOKEN);
        let mut f = frame(&TOKEN, SECRET_PASSWORD, b"pw", b"x");
        f.truncate(f.len() - 1);
        assert_eq!(&s.handle(&f)[1..], b"truncated frame");
    }

    #[test]
    fn new_sessions_get_distinct_tokens() {
        assert_ne!(UnlockSession::new().token(), UnlockSession::new().token());
    }

    #[test]
    fn bind_sets_0600_socket_in_0700_directory() {
        let dir = std::env::temp_dir().join(format!(
            "knirv-u2-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        let sock = dir.join("unlock.sock");
        let _listener = bind_0600(&sock).expect("bind");
        let sock_mode = std::fs::metadata(&sock).unwrap().permissions().mode() & 0o777;
        let dir_mode = std::fs::metadata(&dir).unwrap().permissions().mode() & 0o777;
        assert_eq!(sock_mode, 0o600);
        assert_eq!(dir_mode, 0o700);
    }

    #[test]
    fn loose_parent_directory_is_refused() {
        let dir = std::env::temp_dir().join(format!(
            "knirv-u2-loose-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o755)).unwrap();
        assert!(bind_0600(&dir.join("unlock.sock")).is_err());
    }
}
