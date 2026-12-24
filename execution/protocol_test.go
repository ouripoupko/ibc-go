package execution

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/ouripoupko/ibc-go/common"
)

func TestProtocolVersionOf(t *testing.T) {
	for _, c := range []struct {
		fields map[string]any
		want   uint64
		bad    bool
	}{
		{map[string]any{}, 1, false}, // a deploy from before versions
		{map[string]any{KeyProtocolVersion: nil}, 1, false},
		{map[string]any{KeyProtocolVersion: json.Number("1")}, 1, false},
		{map[string]any{KeyProtocolVersion: json.Number("7")}, 7, false},
		{map[string]any{KeyProtocolVersion: float64(2)}, 2, false},
		{map[string]any{KeyProtocolVersion: json.Number("0")}, 0, true},
		{map[string]any{KeyProtocolVersion: json.Number("-1")}, 0, true},
		{map[string]any{KeyProtocolVersion: json.Number("1.5")}, 0, true},
		{map[string]any{KeyProtocolVersion: "1"}, 0, true},
	} {
		got, err := ProtocolVersionOf(c.fields)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("ProtocolVersionOf(%v) = %d, %v; want %d, error %v", c.fields, got, err, c.want, c.bad)
		}
	}
	if !SupportsProtocol(ProtocolVersion) || !SupportsProtocol(MinProtocolVersion) || SupportsProtocol(ProtocolVersion+1) ||
		SupportsProtocol(0) {
		t.Errorf("SupportsProtocol does not match %d to %d", MinProtocolVersion, ProtocolVersion)
	}
}

// A node applies nothing of a contract whose protocol version it does not run.
func TestReplayRefusesUnsupportedProtocol(t *testing.T) {
	deploy := Record{Action: ActionDeployContract, Index: 1, Message: Message{Fields: map[string]any{
		KeyProtocolVersion: json.Number("999"), common.KeyPID: "0x1"}}}
	if _, err := ReplayRoot("0x1", "c", []Record{deploy}); !errors.Is(err, ErrUnsupportedProtocol) {
		t.Fatalf("ReplayRoot of a version 999 contract: %v, want ErrUnsupportedProtocol", err)
	}
}
