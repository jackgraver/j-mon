//! Lines in the server's journal from `export`, whose stderr goes to the
//! collector instead.

use std::env;
use std::os::unix::net::UnixDatagram;
use std::path::PathBuf;

/// Where journald takes entries from any user, one datagram each: lines of
/// `FIELD=value`.
const SOCKET: &str = "/run/systemd/journal/socket";

/// What `j-mon-agent logs` and `journalctl -t` know the line by. An export is
/// not part of the service's unit.
const IDENTIFIER: &str = "j-mon-agent";

pub enum Priority {
    Warning = 4,
    Info = 6,
}

/// Log one line, if that can be done at once. Without a journal, or with one
/// that is not keeping up, there is no line.
pub fn log(priority: Priority, message: &str) {
    let socket = env::var_os("J_MON_JOURNAL_SOCKET").map_or_else(|| PathBuf::from(SOCKET), PathBuf::from);
    let entry = entry(priority, message);
    let _ = UnixDatagram::unbound().and_then(|from| {
        from.set_nonblocking(true)?;
        from.send_to(entry.as_bytes(), socket)
    });
}

fn entry(priority: Priority, message: &str) -> String {
    // A line break would start another field.
    let message = message.replace(|c: char| c.is_control(), " ");
    format!("PRIORITY={}\nSYSLOG_IDENTIFIER={IDENTIFIER}\nMESSAGE={message}\n", priority as u8)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_message_cannot_add_fields() {
        assert_eq!(
            entry(Priority::Info, "a\nPRIORITY=0\u{1b}[2J"),
            "PRIORITY=6\nSYSLOG_IDENTIFIER=j-mon-agent\nMESSAGE=a PRIORITY=0 [2J\n"
        );
    }
}
