package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/execution"
)

// actionGetLogs reads the events a contract emitted, as eth_getLogs does.
const actionGetLogs = "get_logs"

// logsRequest is a get_logs query's body.
type logsRequest struct {
	From  uint64 `json:"from"`  // the first ledger index; 0 or 1: from the start
	Limit int    `json:"limit"` // about how many logs; 0: execution.DefaultLogLimit
	// Event is an event of the source, by name or signature: the logs'
	// first topic. Not with topics[0].
	Event string `json:"event"`
	// Address is a contract of the agreement, or a list of them.
	Address json.RawMessage `json:"address"`
	// Topics, by position: null (any), a topic, or a list of topics (any of
	// them).
	Topics []json.RawMessage `json:"topics"`
}

// getLogs answers a get_logs query: one page of the contract's logs that pass
// its filter, decoded with the source's ABIs.
func (d *Dispatcher) getLogs(ctx context.Context, record execution.Record, body []byte) (any, error) {
	sq, err := parseQuery(body)
	if err != nil {
		return nil, err
	}
	c, err := d.authorize(sq, actionGetLogs, record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	// The logs are the history of what the event stream tells.
	if err := d.canHear(c, record.Contract); err != nil {
		return nil, err
	}
	_, guest, err := d.navigator.Guest(record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	var req logsRequest
	if strings.TrimSpace(sq.Query.Body) != "" {
		if err := json.Unmarshal([]byte(sq.Query.Body), &req); err != nil {
			return nil, fmt.Errorf("get_logs body: %w", err)
		}
	}
	set, err := d.abiSet(record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	filter, err := req.filter(set)
	if err != nil {
		return nil, err
	}
	var page execution.LogPage
	if guest {
		// A guest has no copy: a host reads the logs of its copy.
		page, err = d.consensus.Logs(ctx, record.Agent, record.Contract, req.From, req.Limit, filter)
	} else {
		page, err = d.navigator.Logs(record.Agent, record.Contract, req.From, req.Limit, filter)
	}
	if err != nil {
		return nil, err
	}
	for i := range page.Logs {
		page.Logs[i].Log = set.DecodeLog(page.Logs[i].Log)
	}
	return page, nil
}

func (r logsRequest) filter(set *common.ABISet) (execution.LogFilter, error) {
	var f execution.LogFilter
	addresses, err := oneOrMany(r.Address)
	if err != nil {
		return f, fmt.Errorf("get_logs address: %w", err)
	}
	for _, a := range addresses {
		if !ethcommon.IsHexAddress(a) {
			return f, fmt.Errorf("get_logs address: %q is not an address", a)
		}
		f.Addresses = append(f.Addresses, ethcommon.HexToAddress(a))
	}
	for i, raw := range r.Topics {
		topics, err := oneOrMany(raw)
		if err != nil {
			return f, fmt.Errorf("get_logs topics[%d]: %w", i, err)
		}
		var hashes []ethcommon.Hash
		for _, t := range topics {
			b, err := hexutil.Decode(t)
			if err != nil || len(b) != 32 {
				return f, fmt.Errorf("get_logs topics[%d]: %q is not a 32-byte hex topic", i, t)
			}
			hashes = append(hashes, ethcommon.BytesToHash(b))
		}
		f.Topics = append(f.Topics, hashes)
	}
	if r.Event != "" {
		if len(f.Topics) > 0 && len(f.Topics[0]) > 0 {
			return f, errors.New("get_logs: give event or topics[0], not both")
		}
		topic, ok := set.Event(r.Event)
		if !ok {
			return f, fmt.Errorf("get_logs: no single event %s in the source (name it by its signature if several have that name)", r.Event)
		}
		if len(f.Topics) == 0 {
			f.Topics = [][]ethcommon.Hash{nil}
		}
		f.Topics[0] = []ethcommon.Hash{topic}
	}
	return f, nil
}

// oneOrMany reads null, a string or a list of strings.
func oneOrMany(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, errors.New("want null, a string or a list of strings")
	}
	return many, nil
}

// decodeLogs returns logs decoded with the source's ABIs, in a new slice.
func decodeLogs(set *common.ABISet, logs []common.Log) []common.Log {
	out := make([]common.Log, len(logs))
	for i, l := range logs {
		out[i] = set.DecodeLog(l)
	}
	return out
}
