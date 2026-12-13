// Package v2 contains the dependency-free V2 wire contract.
package v2

import (
	"bytes"
	"encoding/json"
	"errors"
)

const Version = 2

type ReceiveLimits struct {
	MaxBundleMessages int `json:"max_bundle_messages"`
	MaxBundleBytes    int `json:"max_bundle_bytes"`
}

type Hello struct {
	V             int               `json:"v"`
	Type          string            `json:"type"`
	Client        map[string]string `json:"client"`
	Device        map[string]string `json:"device"`
	Platform      map[string]string `json:"platform"`
	ReceiveLimits ReceiveLimits     `json:"receive_limits"`
}

type HelloAck struct {
	V               int            `json:"v"`
	Type            string         `json:"type"`
	ProtocolVersion int            `json:"protocol_version"`
	ReceiveLimits   *ReceiveLimits `json:"receive_limits"`
}

type ServiceInventoryItem struct {
	LocalID     string `json:"local_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Transport   string `json:"transport"`
}

func (item *ServiceInventoryItem) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	localID, err := decodeStringField(fields, "local_id", true)
	if err != nil {
		return err
	}
	name, err := decodeStringField(fields, "name", true)
	if err != nil {
		return err
	}
	description, err := decodeStringField(fields, "description", false)
	if err != nil {
		return err
	}
	transport, err := decodeStringField(fields, "transport", false)
	if err != nil {
		return err
	}
	if _, ok := fields["transport"]; !ok {
		transport = "stdio"
	}
	*item = ServiceInventoryItem{LocalID: localID, Name: name, Description: description, Transport: transport}
	return nil
}

func (mapping *ServiceChannelMapping) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	localID, err := decodeStringField(fields, "local_id", true)
	if err != nil {
		return err
	}
	serviceID, err := decodeStringField(fields, "service_id", true)
	if err != nil {
		return err
	}
	channel, err := decodeStringField(fields, "channel", true)
	if err != nil {
		return err
	}
	*mapping = ServiceChannelMapping{LocalID: localID, ServiceID: serviceID, Channel: channel}
	return nil
}

func decodeStringField(fields map[string]json.RawMessage, name string, required bool) (string, error) {
	raw, ok := fields[name]
	if !ok {
		if required {
			return "", errors.New("missing required string field")
		}
		return "", nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", errors.New("null is not a string field")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	return value, nil
}

type ServiceInventory struct {
	V        int                    `json:"v"`
	Type     string                 `json:"type"`
	Services []ServiceInventoryItem `json:"services"`
}

type ServiceChannelMapping struct {
	LocalID   string `json:"local_id"`
	ServiceID string `json:"service_id"`
	Channel   string `json:"channel"`
}

type InventoryAck struct {
	V        int                     `json:"v"`
	Type     string                  `json:"type"`
	Services []ServiceChannelMapping `json:"services"`
}

type ServiceStatus struct {
	V       int     `json:"v"`
	Type    string  `json:"type"`
	Channel string  `json:"channel"`
	Status  string  `json:"status"`
	Reason  *string `json:"reason"`
}

type MessageEnvelope struct {
	Channel string          `json:"channel"`
	Payload json.RawMessage `json:"payload"`
}

func (message *MessageEnvelope) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	channel, err := decodeStringField(fields, "channel", true)
	if err != nil {
		return err
	}
	payload, ok := fields["payload"]
	if !ok || bytes.Equal(bytes.TrimSpace(payload), []byte("null")) {
		return errors.New("missing required payload field")
	}
	*message = MessageEnvelope{Channel: channel, Payload: append(json.RawMessage(nil), payload...)}
	return nil
}

type Bundle struct {
	V        int               `json:"v"`
	Type     string            `json:"type"`
	BundleID string            `json:"bundle_id"`
	Messages []MessageEnvelope `json:"messages"`
}

type ChannelError struct {
	V       int    `json:"v"`
	Type    string `json:"type"`
	Channel string `json:"channel"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ProtocolErrorFrame struct {
	V       int     `json:"v"`
	Type    string  `json:"type"`
	Code    string  `json:"code"`
	Message *string `json:"message"`
}

// Compatibility names mirror the Python model names.
type V2ReceiveLimits = ReceiveLimits
type V2HelloFrame = Hello
type V2HelloAck = HelloAck
type ServiceInventoryFrame = ServiceInventory
type ServiceInventoryAck = InventoryAck
type V2ServiceStatusFrame = ServiceStatus
type McpMessageEnvelope = MessageEnvelope
type McpBundleFrame = Bundle
type ChannelErrorFrame = ChannelError
