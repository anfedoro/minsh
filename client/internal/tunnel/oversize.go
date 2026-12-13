package tunnel

import "encoding/json"

// oversizedResponse keeps the downstream ID so MINSH completes only this call.
// MCP tool errors can be forwarded verbatim by the server's tool facade.
func oversizedResponse(payload json.RawMessage) json.RawMessage {
	var reply struct {
		Version string `json:"jsonrpc"`
		Method  json.RawMessage
		ID      json.RawMessage
		Result  json.RawMessage
		Error   json.RawMessage
	}
	if json.Unmarshal(payload, &reply) != nil || reply.Version != "2.0" || reply.Method != nil ||
		len(reply.ID) == 0 || string(reply.ID) == "null" || (reply.Result == nil && reply.Error == nil) {
		return nil
	}
	const reason = "MESSAGE_TOO_LARGE: response exceeds the negotiated MINSH bundle size."
	var result struct{ Content []json.RawMessage }
	replacement := map[string]any{"jsonrpc": "2.0", "id": reply.ID}
	if json.Unmarshal(reply.Result, &result) == nil && result.Content != nil {
		replacement["result"] = map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": reason}}}
	} else {
		replacement["error"] = map[string]any{"code": -32000, "message": reason}
	}
	data, _ := json.Marshal(replacement)
	return data
}
