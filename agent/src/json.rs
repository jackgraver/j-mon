//! Picks named fields out of a JSON document, for the one file the agent
//! reads that is JSON (Docker's `config.v2.json`, see `metrics::container`).
//!
//! That file holds each container's environment, which is where secrets
//! live. So this is a cursor rather than a tree: a value is only ever copied
//! out by a caller that asked for its key, everything else is stepped over
//! in place, and [`Malformed`] says nothing about what was being read.
//!
//! A value of an unexpected type reads as absent. A document that ends early
//! or does not parse is an error, so half a file is never taken for a whole.

/// The document is not complete, well-formed JSON.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Malformed;

type Result<T> = std::result::Result<T, Malformed>;

pub struct Reader<'a> {
    bytes: &'a [u8],
    pos: usize,
}

impl<'a> Reader<'a> {
    pub fn new(bytes: &'a [u8]) -> Self {
        Self { bytes, pos: 0 }
    }

    /// Visit each field of the object here. `field` may read the value with
    /// one call; a value it leaves alone is skipped. Not an object: no
    /// fields.
    pub fn object(&mut self, mut field: impl FnMut(&mut Self, &str) -> Result<()>) -> Result<()> {
        if self.peek()? != b'{' {
            return self.skip();
        }
        self.pos += 1;
        if self.peek()? == b'}' {
            self.pos += 1;
            return Ok(());
        }
        loop {
            if self.peek()? != b'"' {
                return Err(Malformed);
            }
            let key = self.quoted()?;
            self.expect(b':')?;
            self.peek()?;
            let start = self.pos;
            field(self, &key)?;
            if self.pos == start {
                self.skip()?;
            }
            match self.peek()? {
                b',' => self.pos += 1,
                b'}' => {
                    self.pos += 1;
                    return Ok(());
                }
                _ => return Err(Malformed),
            }
        }
    }

    pub fn string(&mut self) -> Result<Option<String>> {
        if self.peek()? == b'"' {
            return self.quoted().map(Some);
        }
        self.skip()?;
        Ok(None)
    }

    pub fn boolean(&mut self) -> Result<Option<bool>> {
        Ok(match self.scalar()? {
            b"true" => Some(true),
            b"false" => Some(false),
            _ => None,
        })
    }

    pub fn integer(&mut self) -> Result<Option<i64>> {
        Ok(std::str::from_utf8(self.scalar()?).ok().and_then(|text| text.parse().ok()))
    }

    /// Succeeds only if nothing but whitespace is left.
    pub fn end(mut self) -> Result<()> {
        match self.peek() {
            Err(Malformed) => Ok(()),
            Ok(_) => Err(Malformed),
        }
    }

    /// The bytes of the value here, which is stepped over.
    fn scalar(&mut self) -> Result<&'a [u8]> {
        self.peek()?;
        let start = self.pos;
        self.skip()?;
        Ok(&self.bytes[start..self.pos])
    }

    /// Step over one value of any kind. Counts depth instead of recursing,
    /// so no document can exhaust the stack.
    fn skip(&mut self) -> Result<()> {
        let mut depth = 0usize;
        loop {
            match self.peek()? {
                b'"' => self.skip_quoted()?,
                b'{' | b'[' => {
                    depth += 1;
                    self.pos += 1;
                    continue;
                }
                b'}' | b']' => {
                    depth = depth.checked_sub(1).ok_or(Malformed)?;
                    self.pos += 1;
                }
                b',' | b':' if depth > 0 => {
                    self.pos += 1;
                    continue;
                }
                b'-' | b'0'..=b'9' | b'a'..=b'z' => {
                    while self.bytes.get(self.pos).is_some_and(|b| {
                        b.is_ascii_alphanumeric() || matches!(b, b'-' | b'+' | b'.')
                    }) {
                        self.pos += 1;
                    }
                }
                _ => return Err(Malformed),
            }
            if depth == 0 {
                return Ok(());
            }
        }
    }

    fn skip_quoted(&mut self) -> Result<()> {
        self.pos += 1;
        loop {
            match self.next()? {
                b'"' => return Ok(()),
                b'\\' => {
                    self.next()?;
                }
                _ => {}
            }
        }
    }

    fn quoted(&mut self) -> Result<String> {
        self.pos += 1;
        let mut out = Vec::new();
        loop {
            match self.next()? {
                b'"' => return Ok(String::from_utf8_lossy(&out).into_owned()),
                b'\\' => {
                    let c = match self.next()? {
                        b'n' => '\n',
                        b't' => '\t',
                        b'r' => '\r',
                        b'b' => '\u{8}',
                        b'f' => '\u{c}',
                        b'u' => self.unicode()?,
                        b @ (b'"' | b'\\' | b'/') => b as char,
                        _ => return Err(Malformed),
                    };
                    out.extend_from_slice(c.encode_utf8(&mut [0; 4]).as_bytes());
                }
                b => out.push(b),
            }
        }
    }

    /// The character of a `\u` escape, whose `\u` has been read. A character
    /// outside the BMP is two escapes; half of one becomes U+FFFD.
    fn unicode(&mut self) -> Result<char> {
        let high = self.hex4()?;
        if (0xd800..0xdc00).contains(&high) && self.bytes[self.pos..].starts_with(b"\\u") {
            let after_high = self.pos;
            self.pos += 2;
            let low = self.hex4()?;
            if (0xdc00..0xe000).contains(&low) {
                let c = 0x10000 + ((high - 0xd800) << 10) + (low - 0xdc00);
                return Ok(char::from_u32(c).unwrap_or(char::REPLACEMENT_CHARACTER));
            }
            self.pos = after_high;
        }
        Ok(char::from_u32(high).unwrap_or(char::REPLACEMENT_CHARACTER))
    }

    fn hex4(&mut self) -> Result<u32> {
        let mut value = 0;
        for _ in 0..4 {
            value = value * 16 + (self.next()? as char).to_digit(16).ok_or(Malformed)?;
        }
        Ok(value)
    }

    /// The next byte that is not whitespace, without consuming it.
    fn peek(&mut self) -> Result<u8> {
        while let Some(&b) = self.bytes.get(self.pos) {
            if !matches!(b, b' ' | b'\t' | b'\n' | b'\r') {
                return Ok(b);
            }
            self.pos += 1;
        }
        Err(Malformed)
    }

    fn next(&mut self) -> Result<u8> {
        let b = *self.bytes.get(self.pos).ok_or(Malformed)?;
        self.pos += 1;
        Ok(b)
    }

    fn expect(&mut self, want: u8) -> Result<()> {
        if self.peek()? != want {
            return Err(Malformed);
        }
        self.pos += 1;
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The value of a top-level key, read as a string.
    fn text(doc: &str, want: &str) -> Result<Option<String>> {
        let mut found = None;
        let mut r = Reader::new(doc.as_bytes());
        r.object(|r, key| {
            if key == want {
                found = r.string()?;
            }
            Ok(())
        })?;
        r.end()?;
        Ok(found)
    }

    #[test]
    fn finds_a_key_past_values_of_every_kind() {
        let doc = r#" { "n": -1.5e+3, "t":true, "z":null, "e":{}, "l":[], "a":[{"want":"no"},["]}"],2],
            "o":{"want":"no","deep":{"x":[1,{"y":"}"}]}}, "s":"\"want\":\"no\"", "want" : "yes" } "#;
        assert_eq!(text(doc, "want"), Ok(Some("yes".into())), "only the top-level key, never a nested one");
        assert_eq!(text(doc, "absent"), Ok(None));
        assert_eq!(text("{}", "want"), Ok(None));
    }

    #[test]
    fn unescapes_strings_and_keys() {
        let doc = r#"{"w\u0061nt":"a\"b\\c\/d\n\u00e9\ud83d\ude00 é"}"#;
        assert_eq!(text(doc, "want"), Ok(Some("a\"b\\c/d\né😀 é".into())));
        assert_eq!(text(r#"{"want":"\ud83dx\udc00"}"#, "want"), Ok(Some("\u{fffd}x\u{fffd}".into())));
        assert_eq!(text(r#"{"want":"\ud83d\u0041"}"#, "want"), Ok(Some("\u{fffd}A".into())));
        assert_eq!(text(r#"{"want":"\q"}"#, "want"), Err(Malformed));
        assert_eq!(text(r#"{"want":"\u12"}"#, "want"), Err(Malformed));
    }

    #[test]
    fn a_value_of_another_type_is_absent() {
        for doc in [r#"{"want":null}"#, r#"{"want":7}"#, r#"{"want":{"a":1}}"#, r#"{"want":["x"]}"#] {
            assert_eq!(text(doc, "want"), Ok(None), "{doc}");
        }
        let mut seen = Vec::new();
        Reader::new(br#"{"a":12,"b":"12","c":1.5,"d":true,"e":null,"f":-3}"#)
            .object(|r, _| {
                seen.push(r.integer()?);
                Ok(())
            })
            .unwrap();
        assert_eq!(seen, vec![Some(12), None, None, None, None, Some(-3)]);
        let mut seen = Vec::new();
        Reader::new(br#"{"a":true,"b":false,"c":"true","d":1}"#)
            .object(|r, _| {
                seen.push(r.boolean()?);
                Ok(())
            })
            .unwrap();
        assert_eq!(seen, vec![Some(true), Some(false), None, None]);
    }

    #[test]
    fn every_truncation_is_an_error() {
        let doc = r#"{"a":{"b":[1,"x\u0041",null]},"want":"yes","c":true}"#;
        assert_eq!(text(doc, "want"), Ok(Some("yes".into())));
        for end in 0..doc.len() {
            assert_eq!(text(&doc[..end], "want"), Err(Malformed), "cut at {end}");
        }
    }

    #[test]
    fn rejects_what_is_not_json() {
        for doc in ["", "nonsense}", "{want:1}", r#"{"a" 1}"#, r#"{"a":1 "b":2}"#, r#"{"a":}"#, r#"{"a":1}{"#, "\0\0\0"] {
            assert_eq!(text(doc, "want"), Err(Malformed), "{doc:?}");
        }
    }

    #[test]
    fn deep_nesting_does_not_exhaust_the_stack() {
        let doc = format!(r#"{{"a":{}{},"want":"yes"}}"#, "[".repeat(500_000), "]".repeat(500_000));
        assert_eq!(text(&doc, "want"), Ok(Some("yes".into())));
    }
}
