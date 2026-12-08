package vmedisv2

import (
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"reflect"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Crypt encrypts and decrypts like vmedis' JavaScript: a repeating-key XOR of
// the JSON's UTF-16 code units, not of its UTF-8 bytes. The two only differ
// after a non-ASCII character, which is one or two code units but more bytes.
type Crypt struct {
	Key string
}

func NewCrypt(key string) *Crypt {
	return &Crypt{Key: key}
}

// EncryptToUnicode encrypts any value using Crypt.Encrypt, then encodes each UTF-16 code unit of the encrypted output
// as its corresponding "\uXXXX" Unicode hexadecimal escape sequence.
func (c *Crypt) EncryptToUnicode(s any) (string, error) {
	encrypted, err := c.Encrypt(s)
	if err != nil {
		return "", fmt.Errorf("encrypt string: %w", err)
	}

	escaped := ""
	for _, unit := range utf16.Encode([]rune(string(encrypted))) {
		escaped += fmt.Sprintf("\\u%04X", unit)
	}

	return escaped, nil
}

// DecryptFromUnicode takes a string containing encrypted UTF-16 code units in "\uXXXX" (or "\xHH") unicode/hexadecimal escapes
// (optionally mixed with normal characters), decodes them, and then decrypts them into vPtr.
func (c *Crypt) DecryptFromUnicode(escaped string, vPtr any) error {
	var units []uint16

	for i := 0; i < len(escaped); {
		// Try to match \uXXXX format
		if i+5 < len(escaped) && escaped[i] == '\\' && (escaped[i+1] == 'u' || escaped[i+1] == 'U') {
			var v int
			_, err := fmt.Sscanf(escaped[i+2:i+6], "%04X", &v)
			if err != nil {
				return fmt.Errorf("parse \\uXXXX at position %d: %w", i, err)
			}
			units = append(units, uint16(v))
			i += 6
		} else if i+3 < len(escaped) && escaped[i] == '\\' && (escaped[i+1] == 'x' || escaped[i+1] == 'X') {
			// Try to match \xHH format
			var v int
			_, err := fmt.Sscanf(escaped[i+2:i+4], "%02X", &v)
			if err != nil {
				return fmt.Errorf("parse \\xHH at position %d: %w", i, err)
			}
			units = append(units, uint16(v))
			i += 4
		} else {
			// If not escaped, treat as a normal character.
			r, size := utf8.DecodeRuneInString(escaped[i:])
			units = utf16.AppendRune(units, r)
			i += size
		}
	}

	err := c.Decrypt([]byte(string(utf16.Decode(units))), vPtr)
	if err != nil {
		return fmt.Errorf("decrypt code units to %T: %w", vPtr, err)
	}

	return nil
}

// EncryptToURLEncoded encrypts any value using Crypt.Encrypt, then URL-escapes the encrypted bytes
// like JavaScript's encodeURIComponent, which is what vmedis decodes them with.
func (c *Crypt) EncryptToURLEncoded(v any) (string, error) {
	encrypted, err := c.Encrypt(v)
	if err != nil {
		return "", fmt.Errorf("encrypt to URL encoded: %w", err)
	}

	// QueryEscape encodes a space as "+", which decodeURIComponent leaves as
	// a literal "+", corrupting the encrypted bytes. A literal "+" is
	// escaped as "%2B", so every remaining "+" is a space.
	return strings.ReplaceAll(url.QueryEscape(string(encrypted)), "+", "%20"), nil
}

// DecryptFromURLEncodedToString takes a URL-encoded encrypted string, decodes and decrypts it, and returns the plaintext as a string.
func (c *Crypt) DecryptFromURLEncodedToString(urlEncoded string) (string, error) {
	var s string
	if err := c.DecryptFromURLEncoded(urlEncoded, &s); err != nil {
		return "", fmt.Errorf("decrypt from URL encoded to %T: %w", s, err)
	}

	return s, nil
}

// DecryptFromURLEncoded takes a URL-encoded encrypted string, decodes and decrypts it into vPtr.
func (c *Crypt) DecryptFromURLEncoded(urlEncoded string, vPtr any) error {
	// PathUnescape, unlike QueryUnescape, keeps "+" as is, like
	// JavaScript's decodeURIComponent.
	encryptedStr, err := url.PathUnescape(urlEncoded)
	if err != nil {
		return fmt.Errorf("unescape URL encoded: %w", err)
	}

	if err := c.Decrypt([]byte(encryptedStr), vPtr); err != nil {
		return fmt.Errorf("decrypt from URL encoded to %T: %w", vPtr, err)
	}

	return nil
}

// DecryptString decrypts the input encrypted byte slice and
// unmarshals the result into a string.
func (c *Crypt) DecryptString(data []byte) (string, error) {
	var s string
	if err := c.Decrypt(data, &s); err != nil {
		return "", fmt.Errorf("decrypt to string: %w", err)
	}

	return s, nil
}

// Encrypt takes an arbitrary object, marshals it to JSON, and encrypts it using a repeating-key XOR.
func (c *Crypt) Encrypt(v any) ([]byte, error) {
	plainBytes, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal to JSON: %w", err)
	}

	return c.xor(plainBytes), nil
}

// Decrypt takes an "encrypted" byte slice and unmarshals the decrypted JSON into vPtr.
// vPtr should be a pointer to the expected Go type.
func (c *Crypt) Decrypt(data []byte, vPtr any) error {
	if len(data) == 0 {
		if vPtr != nil {
			// set vPtr to its zero value using reflection
			rv := reflect.ValueOf(vPtr)
			if rv.Kind() == reflect.Ptr && !rv.IsNil() && rv.Elem().CanSet() {
				rv.Elem().Set(reflect.Zero(rv.Elem().Type()))
			}
		}
		return nil
	}

	decrypted := c.xor(data)

	if err := json.Unmarshal(decrypted, vPtr); err != nil {
		log.Printf("failed to unmarshal to %T: %s", vPtr, string(decrypted))
		return fmt.Errorf("unmarshal to %T: %w", vPtr, err)
	}

	return nil
}

// xor XORs each UTF-16 code unit of the UTF-8 encoded data with the repeated
// key, and returns the result encoded in UTF-8. The key is ASCII, so it only
// changes a code unit's low 7 bits, and surrogate pairs stay valid.
func (c *Crypt) xor(data []byte) []byte {
	units := utf16.Encode([]rune(string(data)))
	for i := range units {
		units[i] ^= uint16(c.Key[i%len(c.Key)])
	}

	return []byte(string(utf16.Decode(units)))
}
