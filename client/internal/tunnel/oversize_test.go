package tunnel

import (
	"encoding/json"
	"strings"
	"testing"

	"minsh/client/internal/v2"
)

func TestOversizedReplyKeepsTheChannel(t *testing.T) {
	e := New(nil, Config{MaxBundleBytes: 512})
	for _, id := range []string{`"read-1"`, "9007199254740993"} {
		payload := json.RawMessage(`{"jsonrpc":"2.0","id":` + id + `,"result":{"content":[{"type":"text","text":"` + strings.Repeat("a", 4096) + `"}]}}`)
		if err := e.EnqueueData("minsh", payload); err != nil {
			t.Fatal(err)
		}
		item := <-e.data
		b, err := v2.ValidateBundle(item.frame, 1, 512, map[string]bool{"minsh": true})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			ID     json.RawMessage
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if json.Unmarshal(b.Messages[0].Payload, &got) != nil || string(got.ID) != id || !got.Result.IsError || !strings.Contains(got.Result.Content[0].Text, "MESSAGE_TOO_LARGE") {
			t.Fatalf("wrong correlated error: %s", item.frame)
		}
	}
	small := json.RawMessage(`{"jsonrpc":"2.0","id":3,"result":{"content":[]}}`)
	if err := e.EnqueueData("minsh", small); err != nil {
		t.Fatal(err)
	}
	b, err := v2.ValidateBundle((<-e.data).frame, 1, 512, map[string]bool{"minsh": true})
	if err != nil || string(b.Messages[0].Payload) != string(small) || len(e.control) != 0 {
		t.Fatal("channel did not carry the next reply", err)
	}
}
