package v2

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type BundleBuilder struct {
	bundleID              string
	maxMessages, maxBytes int
	messageBytes          [][]byte
	encoded               []byte
}

func NewBundleBuilder(bundleID string, maxMessages, maxBytes int) (*BundleBuilder, error) {
	if maxMessages <= 0 || maxBytes <= 0 || !utf8.ValidString(bundleID) {
		return nil, invalid(InvalidBundle)
	}
	b := &BundleBuilder{bundleID: bundleID, maxMessages: maxMessages, maxBytes: maxBytes}
	b.encoded = b.header()
	return b, nil
}

func (b *BundleBuilder) header() []byte {
	id, _ := marshalString(b.bundleID)
	return append([]byte(`{"v":2,"type":"mcp_bundle","bundle_id":`), append(id, []byte(`,"messages":[`)...)...)
}

func marshalString(value string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSuffix(out.String(), "\n")), nil
}

func (b *BundleBuilder) Append(channel string, payload json.RawMessage) error {
	if !utf8.ValidString(channel) {
		return invalid(InvalidPayload)
	}
	if err := validPayload(payload); err != nil {
		return err
	}
	channelBytes, _ := marshalString(channel)
	message := append([]byte(`{"channel":`), channelBytes...)
	message = append(message, []byte(`,"payload":`)...)
	message = append(message, bytes.TrimSpace(payload)...)
	message = append(message, '}')
	separator := 0
	if len(b.messageBytes) > 0 {
		separator = 1
	}
	candidate := append([]byte(nil), b.encoded...)
	candidate = append(candidate, make([]byte, separator)...)
	candidate = append(candidate, message...)
	candidate = append(candidate, []byte(`]}`)...)
	candidateSize := len(candidate)
	if len(b.messageBytes) == 0 && candidateSize > b.maxBytes {
		return invalid(MessageTooLarge)
	}
	if len(b.messageBytes) >= b.maxMessages || candidateSize > b.maxBytes {
		return invalid(BundleTooLarge)
	}
	b.messageBytes = append(b.messageBytes, message)
	b.encoded = append(b.encoded, make([]byte, separator)...)
	b.encoded = append(b.encoded, message...)
	return nil
}

func (b *BundleBuilder) Len() int { return len(b.messageBytes) }
func (b *BundleBuilder) Bytes() []byte {
	result := append([]byte(nil), b.encoded...)
	result = append(result, []byte(`]}`)...)
	return result
}
func (b *BundleBuilder) Build() (Bundle, error) {
	if len(b.messageBytes) == 0 {
		return Bundle{}, invalid(InvalidBundle)
	}
	var result Bundle
	if err := decode(b.Bytes(), 0, &result); err != nil {
		return result, invalid(InvalidBundle)
	}
	return result, nil
}
