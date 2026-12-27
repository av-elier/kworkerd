package stager

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

// MaxJSONDepth bounds object/array nesting across JSONC stripping, duplicate-key
// checking, and decoding so deeply nested inputs cannot exhaust stack or CPU.
const MaxJSONDepth = 100

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// stripJSONC validates UTF-8, strips at most one leading UTF-8 BOM, rejects
// raw control characters, unpaired UTF-16 surrogates, unterminated strings or
// block comments, and excessive nesting, replaces comments with ASCII spaces
// (preserving CR/LF), and strips a single trailing comma before } or ].
// All errors carry fixed sanitized messages.
func stripJSONC(in []byte) ([]byte, error) {
	if !utf8.Valid(in) {
		return nil, invalidWranglerErr("wrangler.json contains invalid UTF-8")
	}
	in = bytes.TrimPrefix(in, utf8BOM)
	// A second BOM is rejected (at most one leading BOM is allowed).
	if bytes.HasPrefix(in, utf8BOM) {
		return nil, invalidWranglerErr("wrangler.json contains unexpected BOM")
	}
	noComments, err := stripCommentsAndValidate(in)
	if err != nil {
		return nil, err
	}
	return stripTrailingCommas(noComments), nil
}

func stripCommentsAndValidate(in []byte) ([]byte, error) {
	out := make([]byte, 0, len(in))
	depth := 0
	for i := 0; i < len(in); {
		c := in[i]
		switch c {
		case '"':
			end, err := scanJSONString(in, i)
			if err != nil {
				return nil, err
			}
			out = append(out, in[i:end]...)
			i = end
		case '/':
			if i+1 >= len(in) {
				out = append(out, c)
				i++
				continue
			}
			switch in[i+1] {
			case '/':
				// Replace line comment with one space; leave CR/LF intact.
				out = append(out, ' ')
				i += 2
				for i < len(in) && in[i] != '\n' && in[i] != '\r' {
					i++
				}
			case '*':
				// Replace block comment with one space while preserving CR/LF.
				out = append(out, ' ')
				i += 2
				closed := false
				for i < len(in) {
					if in[i] == '*' && i+1 < len(in) && in[i+1] == '/' {
						i += 2
						closed = true
						break
					}
					if in[i] == '\n' || in[i] == '\r' {
						out = append(out, in[i])
					}
					i++
				}
				if !closed {
					return nil, invalidWranglerErr("wrangler.json contains unterminated block comment")
				}
			default:
				out = append(out, c)
				i++
			}
		case '{', '[':
			depth++
			if depth > MaxJSONDepth {
				return nil, invalidWranglerErr("wrangler.json exceeds maximum nesting depth")
			}
			out = append(out, c)
			i++
		case '}', ']':
			if depth > 0 {
				depth--
			}
			out = append(out, c)
			i++
		default:
			out = append(out, c)
			i++
		}
	}
	return out, nil
}

// scanJSONString validates a double-quoted JSON string starting at start and
// returns the index immediately after its closing quote.
func scanJSONString(in []byte, start int) (int, error) {
	i := start + 1
	for i < len(in) {
		c := in[i]
		if c == '"' {
			return i + 1, nil
		}
		if c < 0x20 {
			return 0, invalidWranglerErr("wrangler.json string contains control character")
		}
		if c != '\\' {
			i++
			continue
		}
		if i+1 >= len(in) {
			return 0, invalidWranglerErr("wrangler.json contains unterminated string escape")
		}
		esc := in[i+1]
		if esc != 'u' {
			i += 2
			continue
		}
		u, next, err := parseUnicodeEscape(in, i)
		if err != nil {
			return 0, err
		}
		if u >= 0xDC00 && u <= 0xDFFF {
			return 0, invalidWranglerErr("wrangler.json contains unpaired UTF-16 surrogate")
		}
		if u >= 0xD800 && u <= 0xDBFF {
			if next+1 >= len(in) || in[next] != '\\' || in[next+1] != 'u' {
				return 0, invalidWranglerErr("wrangler.json contains unpaired UTF-16 surrogate")
			}
			u2, next2, err := parseUnicodeEscape(in, next)
			if err != nil {
				return 0, err
			}
			if u2 < 0xDC00 || u2 > 0xDFFF {
				return 0, invalidWranglerErr("wrangler.json contains unpaired UTF-16 surrogate")
			}
			i = next2
			continue
		}
		i = next
	}
	return 0, invalidWranglerErr("wrangler.json contains unterminated string")
}

func parseUnicodeEscape(in []byte, slashIdx int) (uint16, int, error) {
	if slashIdx+6 > len(in) {
		return 0, 0, invalidWranglerErr("wrangler.json contains invalid unicode escape")
	}
	v, err := strconv.ParseUint(string(in[slashIdx+2:slashIdx+6]), 16, 16)
	if err != nil {
		return 0, 0, invalidWranglerErr("wrangler.json contains invalid unicode escape")
	}
	return uint16(v), slashIdx + 6, nil
}

// stripTrailingCommas removes a single comma immediately preceding } or ]
// when the comma followed a value-closing token (allowing whitespace/comments
// both before and after the comma). Malformed sequences such as {,}, [,], or
// [1,,] remain invalid for strict JSON parsing.
func stripTrailingCommas(in []byte) []byte {
	out := make([]byte, 0, len(in))
	var last byte
	pendingComma := -1
	for i := 0; i < len(in); {
		c := in[i]
		if c == '"' {
			end := skipValidString(in, i)
			out = append(out, in[i:end]...)
			last = '"'
			pendingComma = -1
			i = end
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			out = append(out, c)
			i++
			continue
		}
		if c == ',' {
			if isValueClosingByte(last) {
				pendingComma = len(out)
			} else {
				pendingComma = -1
			}
			out = append(out, c)
			last = ','
			i++
			continue
		}
		if c == '}' || c == ']' {
			if pendingComma >= 0 {
				out[pendingComma] = ' '
				pendingComma = -1
			}
			out = append(out, c)
			last = c
			i++
			continue
		}
		out = append(out, c)
		last = c
		pendingComma = -1
		i++
	}
	return out
}

func skipValidString(in []byte, start int) int {
	for i := start + 1; i < len(in); i++ {
		if in[i] == '\\' {
			i++
			continue
		}
		if in[i] == '"' {
			return i + 1
		}
	}
	return len(in)
}

func isValueClosingByte(b byte) bool {
	return b == '"' || b == '}' || b == ']' || (b >= '0' && b <= '9') || b == 'e' || b == 'l'
}

type jsonFrame struct {
	isObj     bool
	expectKey bool
	keys      map[string]struct{}
	curKey    string
}

// checkNoDuplicateKeys walks a strictly valid JSON byte slice using decoded,
// case-sensitive keys and reports whether any object repeats a key. dupInVars
// is true only when the duplicate is a direct child of top-level "vars".
func checkNoDuplicateKeys(stripped []byte) (dupInVars bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(stripped))
	dec.UseNumber()
	var stack []jsonFrame

	advanceValue := func() {
		if len(stack) > 0 && stack[len(stack)-1].isObj {
			stack[len(stack)-1].expectKey = true
		}
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, invalidWranglerErr("wrangler.json is not valid JSON")
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				if len(stack)+1 > MaxJSONDepth {
					return false, invalidWranglerErr("wrangler.json exceeds maximum nesting depth")
				}
				stack = append(stack, jsonFrame{isObj: true, expectKey: true, keys: map[string]struct{}{}})
			case '[':
				if len(stack)+1 > MaxJSONDepth {
					return false, invalidWranglerErr("wrangler.json exceeds maximum nesting depth")
				}
				stack = append(stack, jsonFrame{isObj: false})
			case '}', ']':
				if len(stack) == 0 {
					return false, invalidWranglerErr("wrangler.json is not valid JSON")
				}
				stack = stack[:len(stack)-1]
				advanceValue()
			}
		case string:
			if len(stack) > 0 && stack[len(stack)-1].isObj && stack[len(stack)-1].expectKey {
				top := &stack[len(stack)-1]
				if _, dup := top.keys[v]; dup {
					if len(stack) == 2 && stack[0].isObj && stack[0].curKey == "vars" {
						return true, &stagercontract.StagerError{
							Code: stagercontract.ExitBindingNameConflict,
							Msg:  "duplicate binding name in wrangler.json vars",
						}
					}
					return false, invalidWranglerErr("wrangler.json contains duplicate key")
				}
				top.keys[v] = struct{}{}
				top.curKey = v
				top.expectKey = false
			} else {
				advanceValue()
			}
		default:
			advanceValue()
		}
	}
}

func invalidWranglerErr(msg string) error {
	return &stagercontract.StagerError{Code: stagercontract.ExitWranglerJsonInvalid, Msg: msg}
}
