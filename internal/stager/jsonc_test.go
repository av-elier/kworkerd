package stager

import (
	"bytes"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestStripJSONCValid(t *testing.T) {
	bom := "\xef\xbb\xbf"
	cases := []struct {
		name string
		in   string
	}{
		{"line comments LF CRLF CR", "{\r\n // c1\r\n \"a\": 1, // c2\r \"b\": 2\n}"},
		{"block comments and $schema URL", `{"$schema":"https://example.com/a/*b*/c.json",/* c */"x":"a//b\"c\\d",}`},
		{"whitespace and comment before trailing comma", `{"a": [1 , /* x */ ], "b": true , "c": false , "d": null , }`},
		{"valid surrogate pair", `{"emoji":"\uD83D\uDE00"}`},
		{"single leading BOM", bom + `{"a":1}`},
		{"depth exactly MaxJSONDepth", strings.Repeat(`{"a":`, MaxJSONDepth) + `1` + strings.Repeat(`}`, MaxJSONDepth)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := stripJSONC([]byte(tc.in))
			if err != nil {
				t.Fatalf("stripJSONC unexpected err: %v", err)
			}
			if _, err := parseWranglerJSON(out); err != nil {
				t.Fatalf("parseWranglerJSON(%q) failed: %v", string(out), err)
			}
		})
	}
	// Line comment at EOF without trailing newline.
	out, err := stripJSONC([]byte(`{"a":1}// eof`))
	if err != nil {
		t.Fatalf("line comment at EOF failed: %v", err)
	}
	if _, err := parseWranglerJSON(out); err != nil {
		t.Fatalf("parseWranglerJSON after EOF comment failed: %v", err)
	}
	// Block comments preserve CR/LF line endings.
	crlfOut, err := stripJSONC([]byte("{\n/*a\r\nb*/\n}"))
	if err != nil || !bytes.Contains(crlfOut, []byte("\r\n")) {
		t.Fatalf("CR/LF inside block comment not preserved: %q err=%v", string(crlfOut), err)
	}
}

func TestStripJSONCRejectsMalformed(t *testing.T) {
	const canary = "CANARY_COMMENT_SECRET"
	cases := []struct {
		name string
		in   string
	}{
		{"comment merging tokens", `{"a":1/*` + canary + `*/2}`},
		{"empty object trailing comma", `{,}`},
		{"empty array trailing comma", `[,]`},
		{"double comma", `{"a":1,,}`},
		{"comma comment comma", `[1,/*x*/,]`},
		{"unterminated string", `{"a":"` + canary},
		{"trailing backslash in string at EOF", `{"a":"\`},
		{"raw control char in string", "{\"a\":\"x\ny\"}"},
		{"unterminated block comment", `{"a":1,/*` + canary},
		{"slash-star-slash", `/*/`},
		{"double BOM", "\xef\xbb\xbf\xef\xbb\xbf" + `{"a":1}`},
		{"invalid UTF-8", string([]byte{'{', '"', 0xff, '"', ':', '1', '}'})},
		{"unpaired high surrogate", `{"a":"\uD800"}`},
		{"high surrogate followed by non-surrogate", `{"a":"\uD800\u0041"}`},
		{"unpaired low surrogate", `{"a":"\uDC00"}`},
		{"depth MaxJSONDepth+1 objects", strings.Repeat(`{"a":`, MaxJSONDepth+1) + `1` + strings.Repeat(`}`, MaxJSONDepth+1)},
		{"depth MaxJSONDepth+1 arrays", strings.Repeat(`[`, MaxJSONDepth+1) + `1` + strings.Repeat(`]`, MaxJSONDepth+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stripped, err := stripJSONC([]byte(tc.in))
			if err == nil {
				_, err = parseWranglerJSON(stripped)
			}
			if got := stagercontract.ExitCodeOf(err); got != stagercontract.ExitWranglerJsonInvalid {
				t.Fatalf("expected ExitWranglerJsonInvalid, got code=%d err=%v stripped=%q", got, err, string(stripped))
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("canary leaked in error: %v", err)
			}
		})
	}
}

func TestStripJSONCPreservesSchemaURL(t *testing.T) {
	out, err := stripJSONC([]byte(`{"$schema":"https://json.schemastore.org/wrangler.json"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("https://json.schemastore.org/wrangler.json")) {
		t.Fatalf("URL mangled by stripJSONC: %q", string(out))
	}
}

func TestCheckNoDuplicateKeysScoping(t *testing.T) {
	const canary = "CANARY_DUP_KEY"
	cases := []struct {
		name     string
		in       string
		wantCode int
	}{
		{"distinct case in vars allowed", `{"vars":{"FOO":"1","foo":"2"}}`, stagercontract.ExitOK},
		{"root duplicate -> 10", `{"` + canary + `":1,"` + canary + `":2}`, stagercontract.ExitWranglerJsonInvalid},
		{"nested object duplicate -> 10", `{"durable_objects":{"bindings":[{"a":1,"a":2}]}}`, stagercontract.ExitWranglerJsonInvalid},
		{"nested foo.vars duplicate -> 10", `{"foo":{"vars":{"A":"1","A":"2"}}}`, stagercontract.ExitWranglerJsonInvalid},
		{"duplicate inside vars.OBJ -> 10", `{"vars":{"OBJ":{"a":1,"a":2}}}`, stagercontract.ExitWranglerJsonInvalid},
		{"sibling duplicate after vars -> 10", `{"vars":{"A":"1"},"durable_objects":{"x":1,"x":2}}`, stagercontract.ExitWranglerJsonInvalid},
		{"direct top-level vars duplicate -> 11", `{"vars":{"` + canary + `":"1","` + canary + `":"2"}}`, stagercontract.ExitBindingNameConflict},
		{"escaped equivalent in vars -> 11", `{"vars":{"A":"1","\u0041":"2"}}`, stagercontract.ExitBindingNameConflict},
		{"trailing token after dup vars -> 10", `{"vars":{"A":"1","A":"2"}} trailing`, stagercontract.ExitWranglerJsonInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ValidateAndNormalizeConfig([]byte(tc.in), ConfigOptions{
				WorkerName: "hello",
				Inline:     true,
			})
			if tc.wantCode == stagercontract.ExitOK {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				return
			}
			// Cases with unknown keys like "foo" or canary root fail allowlist;
			// test checkNoDuplicateKeys directly for scoping too.
			if tc.name == "nested foo.vars duplicate -> 10" || tc.name == "root duplicate -> 10" {
				_, err = checkOnlyDup([]byte(tc.in))
			}
			if got := stagercontract.ExitCodeOf(err); got != tc.wantCode {
				t.Fatalf("got code=%d (err=%v), want %d", got, err, tc.wantCode)
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("canary leaked in error: %v", err)
			}
		})
	}
}

func checkOnlyDup(raw []byte) (bool, error) {
	stripped, err := stripJSONC(raw)
	if err != nil {
		return false, err
	}
	if _, err := parseWranglerJSON(stripped); err != nil {
		return false, err
	}
	return checkNoDuplicateKeys(stripped)
}
