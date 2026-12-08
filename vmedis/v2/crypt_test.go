package vmedisv2

import (
	"reflect"
	"testing"
)

// The encrypted strings were computed with the JavaScript that vmedis uses:
//
//	[...Array(s.length).keys()].map(i => String.fromCharCode(
//	  s.charCodeAt(i) ^ key.charCodeAt(i % key.length))).join("")
//
// with s = JSON.stringify(value) and key = "abc".
var jsEncrypted = []struct {
	name      string
	value     map[string]string
	encrypted string
}{
	{"ascii", map[string]string{"a": "Jl. X", "b": "y"}, "\u001a@\u0002CXA+\u000eMA:AM@\u0001CXA\u0018@\u001e"},
	{"invisible character", map[string]string{"a": "\u200bJl. X", "b": "y"}, "\u001a@\u0002CXA\u206a(\u000fOB;CNA\u0003@YC\u001bA\u001c"},
	{"two-byte character", map[string]string{"a": "caf\u00e9 X", "b": "y"}, "\u001a@\u0002CXA\u0002\u0003\u0005\u0088B;CNA\u0003@YC\u001bA\u001c"},
	{"surrogate pair", map[string]string{"a": "\U0001F600 X", "b": "y"}, "\u001a@\u0002CXA\U00027262C9@OC\u0000A[@\u001aC\u001f"},
}

func TestCrypt_MatchesJavaScript(t *testing.T) {
	c := NewCrypt("abc")

	for _, tt := range jsEncrypted {
		t.Run(tt.name, func(t *testing.T) {
			encrypted, err := c.Encrypt(tt.value)
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			if string(encrypted) != tt.encrypted {
				t.Errorf("Encrypt got %+q, want %+q", encrypted, tt.encrypted)
			}

			var got map[string]string
			if err := c.Decrypt([]byte(tt.encrypted), &got); err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if !reflect.DeepEqual(got, tt.value) {
				t.Errorf("Decrypt got %+q, want %+q", got, tt.value)
			}
		})
	}
}

func TestCrypt_UnicodeEscapesRoundTrip(t *testing.T) {
	c := NewCrypt("abc")

	for _, tt := range jsEncrypted {
		t.Run(tt.name, func(t *testing.T) {
			escaped, err := c.EncryptToUnicode(tt.value)
			if err != nil {
				t.Fatalf("EncryptToUnicode: %v", err)
			}

			var got map[string]string
			if err := c.DecryptFromUnicode(escaped, &got); err != nil {
				t.Fatalf("DecryptFromUnicode: %v", err)
			}
			if !reflect.DeepEqual(got, tt.value) {
				t.Errorf("got %+q, want %+q", got, tt.value)
			}
		})
	}
}
