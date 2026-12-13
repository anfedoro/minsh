package v2

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateBundlePreservesOpaquePayload(t *testing.T) {
	raw := []byte(`{"v":2,"type":"mcp_bundle","bundle_id":"b","messages":[{"channel":"ch","payload":{"jsonrpc":"2.0","result":{"text":"雪\\n"},"structuredContent":{"x":[1,true]}}}]}`)
	bundle, err := ValidateBundle(raw, 1, len(raw), map[string]bool{"ch": true})
	if err != nil {
		t.Fatalf("ValidateBundle() error = %v", err)
	}
	if string(bundle.Messages[0].Payload) != `{"jsonrpc":"2.0","result":{"text":"雪\\n"},"structuredContent":{"x":[1,true]}}` {
		t.Fatalf("payload was interpreted: %s", bundle.Messages[0].Payload)
	}
}

func TestTransportFramesAllowUnknownAdditiveFields(t *testing.T) {
	ack, err := ValidateHelloAck([]byte(`{"v":2,"type":"hello_ack","protocol_version":2,"future":{"enabled":true}}`))
	if err != nil {
		t.Fatalf("ValidateHelloAck() error = %v", err)
	}
	if ack.ProtocolVersion != Version {
		t.Fatalf("ack = %#v", ack)
	}

	bundle, err := ValidateBundle([]byte(`{"v":2,"type":"mcp_bundle","bundle_id":"b","future":"ignored","messages":[{"channel":"ch","future":1,"payload":{"x":1}}]}`), 1, 1_000, map[string]bool{"ch": true})
	if err != nil {
		t.Fatalf("ValidateBundle() error = %v", err)
	}
	if len(bundle.Messages) != 1 || string(bundle.Messages[0].Payload) != `{"x":1}` {
		t.Fatalf("bundle = %#v", bundle)
	}
}

func TestValidateHelloAckUsesPresenceAwareDefaults(t *testing.T) {
	for _, raw := range []string{
		`{"v":null,"type":"hello_ack"}`,
		`{"v":2,"type":null}`,
		`{"v":2,"type":"hello_ack","protocol_version":null}`,
		`{"v":2,"type":"hello_ack","protocol_version":1}`,
	} {
		if _, err := ValidateHelloAck([]byte(raw)); err == nil || err.Error() != "INVALID_HELLO_ACK" {
			t.Fatalf("raw=%s error=%v, want INVALID_HELLO_ACK", raw, err)
		}
	}
	if _, err := ValidateHelloAck([]byte(`{"type":"hello_ack"}`)); err != nil {
		t.Fatalf("absent default fields rejected: %v", err)
	}
}

func TestValidateHelloUsesPresenceAwareDefaults(t *testing.T) {
	base := `{"client":{"name":"client"},"device":{"name":"device"},"platform":{"name":"platform"},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`
	frame, err := ValidateHello([]byte(base))
	if err != nil {
		t.Fatalf("ValidateHello() error = %v", err)
	}
	if frame.V != Version || frame.Type != "hello" {
		t.Fatalf("frame = %#v, want V=%d Type=hello", frame, Version)
	}

	for _, raw := range []string{
		`{"v":null,"type":"hello","client":{},"device":{},"platform":{},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`,
		`{"v":2,"type":null,"client":{},"device":{},"platform":{},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`,
		`{"v":1,"type":"hello","client":{},"device":{},"platform":{},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`,
		`{"v":2,"type":"not_hello","client":{},"device":{},"platform":{},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`,
	} {
		if _, err := ValidateHello([]byte(raw)); err == nil || err.Error() != InvalidFrame {
			t.Fatalf("raw=%s error=%v, want %s", raw, err, InvalidFrame)
		}
	}
}

func TestValidateHelloRejectsNullNestedMapValues(t *testing.T) {
	for _, field := range []string{"client", "device", "platform"} {
		raw := `{"v":2,"type":"hello","client":{"name":"client"},"device":{"name":"device"},"platform":{"name":"platform"},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`
		raw = strings.Replace(raw, `"`+field+`":{"name":"`+field+`"}`, `"`+field+`":{"name":null}`, 1)
		if _, err := ValidateHello([]byte(raw)); err == nil || err.Error() != InvalidFrame {
			t.Fatalf("field=%s error=%v, want %s", field, err, InvalidFrame)
		}
	}
}

func TestValidateHelloRequiresNestedMaps(t *testing.T) {
	base := `{"v":2,"type":"hello","client":{"name":"client"},"device":{"name":"device"},"platform":{"name":"platform"},"receive_limits":{"max_bundle_messages":1,"max_bundle_bytes":1}}`
	for _, field := range []string{"client", "device", "platform"} {
		raw := strings.Replace(base, `"`+field+`":{"name":"`+field+`"},`, "", 1)
		if _, err := ValidateHello([]byte(raw)); err == nil || err.Error() != InvalidFrame {
			t.Fatalf("field=%s error=%v, want %s", field, err, InvalidFrame)
		}
	}
}

func TestNullableV2FieldsMarshalAsNullWhenUnset(t *testing.T) {
	status, err := json.Marshal(ServiceStatus{V: Version, Type: "service_status", Channel: "ch", Status: "starting"})
	if err != nil {
		t.Fatalf("ServiceStatus marshal error = %v", err)
	}
	if string(status) != `{"v":2,"type":"service_status","channel":"ch","status":"starting","reason":null}` {
		t.Fatalf("ServiceStatus JSON = %s", status)
	}

	protocolError, err := json.Marshal(ProtocolErrorFrame{V: Version, Type: "protocol_error", Code: InvalidFrame})
	if err != nil {
		t.Fatalf("ProtocolErrorFrame marshal error = %v", err)
	}
	if string(protocolError) != `{"v":2,"type":"protocol_error","code":"INVALID_FRAME","message":null}` {
		t.Fatalf("ProtocolErrorFrame JSON = %s", protocolError)
	}
}

func TestHelloAckMarshalIncludesUnsetReceiveLimitsAsNull(t *testing.T) {
	ack, err := json.Marshal(HelloAck{V: Version, Type: "hello_ack", ProtocolVersion: Version})
	if err != nil {
		t.Fatalf("HelloAck marshal error = %v", err)
	}
	if string(ack) != `{"v":2,"type":"hello_ack","protocol_version":2,"receive_limits":null}` {
		t.Fatalf("HelloAck JSON = %s", ack)
	}
}

func TestValidateBundleRejectsMissingOrNullRequiredFieldsButAllowsEmptyStrings(t *testing.T) {
	base := `{"v":2,"type":"mcp_bundle","bundle_id":"","messages":[{"channel":"","payload":{}}]}`
	if _, err := ValidateBundle([]byte(base), 1, len(base), map[string]bool{"": true}); err != nil {
		t.Fatalf("empty required strings rejected: %v", err)
	}
	for _, raw := range []string{
		`{"v":2,"type":"mcp_bundle","messages":[]}`,
		`{"v":2,"type":"mcp_bundle","bundle_id":null,"messages":[]}`,
		`{"v":2,"type":"mcp_bundle","bundle_id":"b","messages":null}`,
		`{"v":2,"type":"mcp_bundle","bundle_id":"b","messages":[{"channel":"ch","payload":null}]}`,
		`{"v":2,"type":"mcp_bundle","bundle_id":"b","messages":[{"channel":"ch"}]}`,
	} {
		if _, err := ValidateBundle([]byte(raw), 1, len(raw), map[string]bool{"ch": true}); err == nil || err.Error() != InvalidBundle {
			t.Fatalf("raw=%s error=%v, want %s", raw, err, InvalidBundle)
		}
	}
}

func TestValidateStringFieldsRequirePresenceNotNonEmpty(t *testing.T) {
	if frame, err := ValidateChannelError([]byte(`{"v":2,"type":"channel_error","channel":"","code":"","message":""}`)); err != nil || frame.Channel != "" {
		t.Fatalf("empty channel error fields rejected: %#v, %v", frame, err)
	}
	if _, err := ValidateChannelError([]byte(`{"v":2,"type":"channel_error","channel":"ch","code":null,"message":"m"}`)); err == nil || err.Error() != InvalidFrame {
		t.Fatalf("null required field error=%v, want %s", err, InvalidFrame)
	}
}

func TestValidateInventoryDefaultsAbsentTransport(t *testing.T) {
	frame, err := ValidateInventory([]byte(`{"v":2,"type":"service_inventory","services":[{"local_id":"local","name":"service","description":"description","future":true}]}`))
	if err != nil {
		t.Fatalf("ValidateInventory() error = %v", err)
	}
	if len(frame.Services) != 1 || frame.Services[0].Transport != "stdio" {
		t.Fatalf("frame = %#v", frame)
	}
}

func TestValidateInventoryRejectsInvalidExplicitTransport(t *testing.T) {
	for _, transport := range []string{`""`, `"tcp"`, `null`} {
		t.Run(transport, func(t *testing.T) {
			raw := []byte(`{"v":2,"type":"service_inventory","services":[{"local_id":"local","name":"service","transport":` + transport + `}]}`)
			_, err := ValidateInventory(raw)
			if err == nil || err.Error() != InvalidFrame {
				t.Fatalf("error = %v, want %s", err, InvalidFrame)
			}
		})
	}
}

func TestValidateInventoryAllowsEmptyStringFields(t *testing.T) {
	frame, err := ValidateInventory([]byte(`{"v":2,"type":"service_inventory","services":[{"local_id":"","name":"","description":"","transport":"stdio"}]}`))
	if err != nil {
		t.Fatalf("ValidateInventory() error = %v", err)
	}
	if frame.Services[0].LocalID != "" || frame.Services[0].Name != "" || frame.Services[0].Description != "" || frame.Services[0].Transport != "stdio" {
		t.Fatalf("frame = %#v", frame)
	}
}

func TestValidateInventoryRejectsNullDescription(t *testing.T) {
	_, err := ValidateInventory([]byte(`{"v":2,"type":"service_inventory","services":[{"local_id":"local","name":"service","description":null}]}`))
	if err == nil || err.Error() != InvalidFrame {
		t.Fatalf("error = %v, want %s", err, InvalidFrame)
	}
}

func TestValidateInventoryRequiresNonNullServices(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "missing", raw: `{"v":2,"type":"service_inventory"}`, want: InvalidFrame},
		{name: "null", raw: `{"v":2,"type":"service_inventory","services":null}`, want: InvalidFrame},
		{name: "empty", raw: `{"v":2,"type":"service_inventory","services":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame, err := ValidateInventory([]byte(test.raw))
			if test.want == "" {
				if err != nil || frame.Services == nil {
					t.Fatalf("frame = %#v, error = %v", frame, err)
				}
				return
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
}

func TestValidateInventoryAckRequiresNonNullServices(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "missing", raw: `{"v":2,"type":"service_inventory_ack"}`, want: "INVALID_INVENTORY_ACK"},
		{name: "null", raw: `{"v":2,"type":"service_inventory_ack","services":null}`, want: "INVALID_INVENTORY_ACK"},
		{name: "empty", raw: `{"v":2,"type":"service_inventory_ack","services":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame, err := ValidateInventoryAck([]byte(test.raw))
			if test.want == "" {
				if err != nil || frame.Services == nil {
					t.Fatalf("frame = %#v, error = %v", frame, err)
				}
				return
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
}

func TestValidateInventoryAckAllowsEmptyAndDuplicateMappings(t *testing.T) {
	raw := []byte(`{"v":2,"type":"service_inventory_ack","services":[{"local_id":"","service_id":"","channel":""},{"local_id":"","service_id":"","channel":""}]}`)
	frame, err := ValidateInventoryAck(raw)
	if err != nil {
		t.Fatalf("ValidateInventoryAck() error = %v", err)
	}
	if len(frame.Services) != 2 {
		t.Fatalf("services = %#v", frame.Services)
	}
}

func TestValidateChannelErrorRequiresMessageAndPreservesCode(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "missing message",
			raw:  `{"v":2,"type":"channel_error","channel":"ch","code":"FUTURE_CODE"}`,
			want: InvalidFrame,
		},
		{
			name: "empty message",
			raw:  `{"v":2,"type":"channel_error","channel":"ch","code":"FUTURE_CODE","message":""}`,
			want: "",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := ValidateChannelError([]byte(test.raw))
			if test.want == "" {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}

	frame, err := ValidateChannelError([]byte(`{"v":2,"type":"channel_error","channel":"ch","code":"FUTURE_CODE","message":"details","future":{"enabled":true}}`))
	if err != nil {
		t.Fatalf("ValidateChannelError() error = %v", err)
	}
	if frame.Code != "FUTURE_CODE" || frame.Message != "details" {
		t.Fatalf("frame = %#v", frame)
	}
}

func TestValidateBundleBoundaries(t *testing.T) {
	base := `{"v":2,"type":"mcp_bundle","bundle_id":"b","messages":[{"channel":"ch","payload":{}}]}`
	for _, test := range []struct {
		name, want string
		raw        string
		channels   map[string]bool
	}{
		{"unknown channel", UnknownChannel, base, map[string]bool{}},
		{"invalid payload", InvalidPayload, strings.Replace(base, `"payload":{}`, `"payload":[]`, 1), map[string]bool{"ch": true}},
		{"invalid bundle", InvalidBundle, strings.Replace(base, `"messages":[`, `"messages":[],`, 1), map[string]bool{"ch": true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := ValidateBundle([]byte(test.raw), 2, len(test.raw), test.channels)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
	_, err := ValidateBundle([]byte(base), 1, len(base)-1, map[string]bool{"ch": true})
	if err == nil || err.Error() != BundleTooLarge {
		t.Fatalf("size error = %v", err)
	}
}

func TestBundleBuilderCountsExactBytesAndRejectsSingleOversize(t *testing.T) {
	b, err := NewBundleBuilder("雪", 2, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Append("通道", json.RawMessage(`{"text":"é\\n"}`)); err != nil {
		t.Fatal(err)
	}
	wire := b.Bytes()
	if len(wire) != len([]byte(string(wire))) {
		t.Fatal("byte count is not UTF-8 byte based")
	}
	if got, err := ValidateBundle(wire, 2, len(wire), map[string]bool{"通道": true}); err != nil || len(got.Messages) != 1 {
		t.Fatalf("built bundle = %#v, error = %v", got, err)
	}

	tiny, err := NewBundleBuilder("b", 1, len(`{"v":2,"type":"mcp_bundle","bundle_id":"b","messages":[]}`)+1)
	if err != nil {
		t.Fatal(err)
	}
	if err := tiny.Append("ch", json.RawMessage(`{"x":"long"}`)); err == nil || err.Error() != MessageTooLarge {
		t.Fatalf("oversize error = %v", err)
	}
	if tiny.Len() != 0 {
		t.Fatal("oversize message was consumed")
	}
}

func TestBundleByteLimitUsesWireJSONSize(t *testing.T) {
	raw := []byte(`{ "v": 2, "type": "mcp_bundle", "bundle_id": "雪", "messages": [ { "channel": "ch", "payload": { "text": "\u96ea", "items": [ 1, true ] } } ] }`)
	compactSize, err := compactJSONSize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if compactSize >= len(raw) {
		t.Fatalf("compact size = %d, raw size = %d", compactSize, len(raw))
	}

	if _, err := ValidateBundle(raw, 1, compactSize, map[string]bool{"ch": true}); err != nil {
		t.Fatalf("max compact size rejected bundle: %v", err)
	}
	if _, err := ValidateBundle(raw, 1, compactSize-1, map[string]bool{"ch": true}); err == nil || err.Error() != BundleTooLarge {
		t.Fatalf("max-1 error = %v, want %s", err, BundleTooLarge)
	}

	probe, err := NewBundleBuilder("雪", 1, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	payload := json.RawMessage(`{ "text": "\u96ea", "items": [ 1, true ] }`)
	if err := probe.Append("ch", payload); err != nil {
		t.Fatalf("probe Append() = %v", err)
	}
	wireSize := len(probe.Bytes())
	if wireSize <= compactSize {
		t.Fatalf("wire size = %d, compact size = %d", wireSize, compactSize)
	}

	for _, maxBytes := range []int{wireSize, wireSize + 1} {
		b, err := NewBundleBuilder("雪", 1, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Append("ch", payload); err != nil {
			t.Fatalf("Append() at maxBytes=%d = %v", maxBytes, err)
		}
		if got := len(b.Bytes()); got > maxBytes {
			t.Fatalf("wire size = %d, maxBytes = %d", got, maxBytes)
		}
	}

	oversized, err := NewBundleBuilder("雪", 1, wireSize-1)
	if err != nil {
		t.Fatal(err)
	}
	if err := oversized.Append("ch", payload); err == nil || err.Error() != MessageTooLarge {
		t.Fatalf("max-1 append error = %v, want %s", err, MessageTooLarge)
	}
	if oversized.Len() != 0 {
		t.Fatalf("oversized message count = %d, want 0", oversized.Len())
	}
}

func TestEffectiveLimitsAndMaps(t *testing.T) {
	limits, err := EffectiveLimits(ReceiveLimits{MaxBundleMessages: 64, MaxBundleBytes: 100}, ReceiveLimits{MaxBundleMessages: 2, MaxBundleBytes: 50})
	if err != nil || limits != (ReceiveLimits{MaxBundleMessages: 2, MaxBundleBytes: 50}) {
		t.Fatalf("limits = %#v, error = %v", limits, err)
	}
	local, channel, err := ChannelMaps([]ServiceChannelMapping{{LocalID: "a", ServiceID: "s", Channel: "c"}})
	if err != nil || local["a"] != "c" || channel["c"] != "a" {
		t.Fatalf("maps = %#v %#v, error = %v", local, channel, err)
	}
}
