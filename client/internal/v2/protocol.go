package v2

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

const (
	UnsupportedProtocol = "UNSUPPORTED_PROTOCOL"
	InvalidFrame        = "INVALID_FRAME"
	InvalidBundle       = "INVALID_BUNDLE"
	BundleTooLarge      = "BUNDLE_TOO_LARGE"
	UnknownChannel      = "UNKNOWN_CHANNEL"
	InvalidPayload      = "INVALID_PAYLOAD"
	QueueFull           = "QUEUE_FULL"
	ServiceUnavailable  = "SERVICE_UNAVAILABLE"
	MessageTooLarge     = "MESSAGE_TOO_LARGE"
)

type Error string

func (e Error) Error() string { return string(e) }

type V2ProtocolError = Error

func invalid(code string) error { return Error(code) }

func decode(raw []byte, maxBytes int, dst any) error {
	if maxBytes > 0 && len(raw) > maxBytes || !utf8.Valid(raw) {
		return invalid(InvalidFrame)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return invalid(InvalidFrame)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(dst); err != nil {
		return invalid(InvalidFrame)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return invalid(InvalidFrame)
	}
	return nil
}

func DecodeJSONFrame(raw []byte, maxBytes int) (map[string]json.RawMessage, error) {
	var frame map[string]json.RawMessage
	if err := decode(raw, maxBytes, &frame); err != nil || frame == nil {
		return nil, invalid(InvalidFrame)
	}
	return frame, nil
}

func ValidateHello(frame []byte) (Hello, error) {
	result := Hello{V: Version, Type: "hello"}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid(InvalidFrame)
	}
	if !hasNonNullFields(frame, "client", "device", "platform", "receive_limits") || !hasNonNullMapValues(frame, "client", "device", "platform") || hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "hello" || !validLimits(result.ReceiveLimits) {
		return result, invalid(InvalidFrame)
	}
	return result, nil
}

func ValidateHelloAck(frame []byte) (HelloAck, error) {
	result := HelloAck{V: Version, Type: "hello_ack", ProtocolVersion: Version}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid("INVALID_HELLO_ACK")
	}
	if hasNullFields(frame, "v", "type", "protocol_version") || result.V != Version || result.Type != "hello_ack" || result.ProtocolVersion != Version {
		return result, invalid("INVALID_HELLO_ACK")
	}
	if result.ReceiveLimits != nil && !validLimits(*result.ReceiveLimits) {
		return result, invalid("INVALID_HELLO_ACK")
	}
	return result, nil
}

func ValidateInventoryAck(frame []byte) (InventoryAck, error) {
	result := InventoryAck{V: Version, Type: "service_inventory_ack"}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid("INVALID_INVENTORY_ACK")
	}
	if !hasNonNullField(frame, "services") {
		return result, invalid("INVALID_INVENTORY_ACK")
	}
	if hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "service_inventory_ack" {
		return result, invalid("INVALID_INVENTORY_ACK")
	}
	if err := validateMappings(result.Services); err != nil {
		return result, err
	}
	return result, nil
}

func ValidateInventory(frame []byte) (ServiceInventory, error) {
	result := ServiceInventory{V: Version, Type: "service_inventory"}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid(InvalidFrame)
	}
	if !hasNonNullField(frame, "services") {
		return result, invalid(InvalidFrame)
	}
	if hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "service_inventory" {
		return result, invalid(InvalidFrame)
	}
	for _, item := range result.Services {
		if item.Transport != "stdio" {
			return result, invalid(InvalidFrame)
		}
	}
	return result, nil
}

func ValidateServiceStatus(frame []byte) (ServiceStatus, error) {
	result := ServiceStatus{V: Version, Type: "service_status"}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid(InvalidFrame)
	}
	if !hasNonNullFields(frame, "channel", "status") || hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "service_status" {
		return result, invalid(InvalidFrame)
	}
	switch result.Status {
	case "starting", "transport_ready", "failed", "stopped":
		return result, nil
	}
	return result, invalid(InvalidFrame)
}

func ValidateChannelError(frame []byte) (ChannelError, error) {
	result := ChannelError{V: Version, Type: "channel_error"}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid(InvalidFrame)
	}
	if !hasNonNullFields(frame, "channel", "code", "message") || hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "channel_error" {
		return result, invalid(InvalidFrame)
	}
	return result, nil
}

func ValidateProtocolError(frame []byte) (ProtocolErrorFrame, error) {
	result := ProtocolErrorFrame{V: Version, Type: "protocol_error"}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid(InvalidFrame)
	}
	if !hasNonNullFields(frame, "code") || hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "protocol_error" {
		return result, invalid(InvalidFrame)
	}
	return result, nil
}

func ValidateBundle(frame []byte, maxMessages, maxBytes int, knownChannels map[string]bool) (Bundle, error) {
	result := Bundle{V: Version, Type: "mcp_bundle"}
	compactSize, err := compactJSONSize(frame)
	if err != nil {
		return result, invalid(InvalidBundle)
	}
	if maxBytes > 0 && compactSize > maxBytes {
		return result, invalid(BundleTooLarge)
	}
	if err := decode(frame, 0, &result); err != nil {
		return result, invalid(InvalidBundle)
	}
	if !hasNonNullFields(frame, "bundle_id", "messages") || hasNullFields(frame, "v", "type") || result.V != Version || result.Type != "mcp_bundle" || maxMessages <= 0 || len(result.Messages) == 0 || len(result.Messages) > maxMessages {
		return result, invalid(InvalidBundle)
	}
	for _, message := range result.Messages {
		if !knownChannels[message.Channel] {
			return result, invalid(UnknownChannel)
		}
		if err := validPayload(message.Payload); err != nil {
			return result, err
		}
	}
	return result, nil
}

func compactJSONSize(raw []byte) (int, error) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return 0, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return 0, err
	}
	var compact bytes.Buffer
	encoder := json.NewEncoder(&compact)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return 0, err
	}
	return compact.Len() - 1, nil
}

func validLimits(value ReceiveLimits) bool {
	return value.MaxBundleMessages > 0 && value.MaxBundleBytes > 0
}

func hasNonNullField(raw []byte, name string) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false
	}
	value, ok := fields[name]
	return ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

func hasNonNullFields(raw []byte, names ...string) bool {
	for _, name := range names {
		if !hasNonNullField(raw, name) {
			return false
		}
	}
	return true
}

func hasNonNullMapValues(raw []byte, names ...string) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false
	}
	for _, name := range names {
		value, ok := fields[name]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(value, &entries); err != nil {
			return false
		}
		for _, entry := range entries {
			if bytes.Equal(bytes.TrimSpace(entry), []byte("null")) {
				return false
			}
		}
	}
	return true
}

func hasNullFields(raw []byte, names ...string) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return true
	}
	for _, name := range names {
		value, ok := fields[name]
		if ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return true
		}
	}
	return false
}

func validPayload(payload json.RawMessage) error {
	if len(payload) == 0 || !utf8.Valid(payload) || !json.Valid(payload) {
		return invalid(InvalidPayload)
	}
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return invalid(InvalidPayload)
	}
	return nil
}

func validateMappings(items []ServiceChannelMapping) error {
	// Presence and JSON types are validated by ServiceChannelMapping.UnmarshalJSON.
	// Duplicate and empty mappings remain accepted here for compatibility; the
	// registry applies generation-local uniqueness and endpoint checks.
	return nil
}

func EffectiveLimits(local, peer ReceiveLimits) (ReceiveLimits, error) {
	if !validLimits(local) || !validLimits(peer) {
		return ReceiveLimits{}, invalid(InvalidFrame)
	}
	return ReceiveLimits{MaxBundleMessages: min(local.MaxBundleMessages, peer.MaxBundleMessages), MaxBundleBytes: min(local.MaxBundleBytes, peer.MaxBundleBytes)}, nil
}

func ChannelMaps(items []ServiceChannelMapping) (map[string]string, map[string]string, error) {
	if err := validateMappings(items); err != nil {
		return nil, nil, err
	}
	localToChannel, channelToLocal := make(map[string]string, len(items)), make(map[string]string, len(items))
	for _, item := range items {
		localToChannel[item.LocalID], channelToLocal[item.Channel] = item.Channel, item.LocalID
	}
	return localToChannel, channelToLocal, nil
}

func ProtocolError(code string) ProtocolErrorFrame {
	return ProtocolErrorFrame{V: Version, Type: "protocol_error", Code: code}
}
func NewChannelError(channel, code, message string) ChannelError {
	return ChannelError{V: Version, Type: "channel_error", Channel: channel, Code: code, Message: message}
}
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
