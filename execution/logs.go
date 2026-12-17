package execution

import (
	"errors"
	"fmt"
	"slices"

	ethcommon "github.com/ethereum/go-ethereum/common"

	"github.com/ouripoupko/ibc-go/common"
)

// LogFilter selects logs as Ethereum's eth_getLogs does. Addresses: the
// emitting contract is one of them (none: any). Topics: position by
// position, the log's topic is one of the hashes there (an empty position:
// any); a log with fewer topics than the filter has positions does not match.
type LogFilter struct {
	Addresses []ethcommon.Address `json:"addresses,omitempty"`
	Topics    [][]ethcommon.Hash  `json:"topics,omitempty"`
}

// Match reports whether l passes the filter.
func (f LogFilter) Match(l common.Log) bool {
	if len(f.Addresses) > 0 && !slices.Contains(f.Addresses, l.Address) {
		return false
	}
	if len(f.Topics) > len(l.Topics) {
		return false
	}
	for i, options := range f.Topics {
		if len(options) > 0 && !slices.Contains(options, l.Topics[i]) {
			return false
		}
	}
	return true
}

// LogEntry is a log with the record that emitted it.
type LogEntry struct {
	common.Log
	Index     uint64 `json:"index"`     // the record's ledger index
	Position  int    `json:"position"`  // the log's place among the record's logs, from 0
	Tx        string `json:"tx"`        // the record's transaction id
	Agent     string `json:"agent"`     // who sent it
	Timestamp string `json:"timestamp"` // its consensus time, as in the record
}

// LogPage is one page of a contract's logs.
type LogPage struct {
	Logs []LogEntry `json:"logs"`
	// Next is the ledger index to ask from for the next page, or, when More
	// is false, for logs applied later.
	Next uint64 `json:"next"`
	More bool   `json:"more"`
	// LogsFrom is the first ledger index whose logs this node kept: the
	// logs of earlier records are not known here.
	LogsFrom uint64 `json:"logs_from"`
}

// Logs bounds: a page stops after the record that brings it to limit logs,
// and after scanning maxScan records that emitted logs, matching or not.
const (
	DefaultLogLimit = 100
	MaxLogLimit     = 1000
	maxLogScan      = 10000
)

var errPageFull = errors.New("page full")

// Logs returns the logs of agent's contract, from records with ledger index
// >= from that this node has applied, that pass filter: at most about limit
// of them (a record's logs are never split between pages).
func (n *Navigator) Logs(agent, contract string, from uint64, limit int, filter LogFilter) (LogPage, error) {
	if limit <= 0 {
		limit = DefaultLogLimit
	}
	limit = min(limit, MaxLogLimit)
	from = max(from, 1)
	doc := n.contracts(agent).Document(contract)
	exists, err := doc.Exists()
	if err != nil {
		return LogPage{}, err
	}
	if !exists {
		return LogPage{}, fmt.Errorf("%w %q of agent %q", ErrUnknownContract, contract, agent)
	}
	// Only what was applied: a record being applied may have its logs kept
	// before the cursor moves past it.
	cursor, err := readCursor(doc)
	if err != nil {
		return LogPage{}, err
	}
	fields, err := doc.Fields()
	if err != nil {
		return LogPage{}, err
	}
	logsFrom, err := toIndex(fields[KeyLogsFrom])
	if err != nil {
		return LogPage{}, err
	}
	if logsFrom == 0 {
		logsFrom = cursor + 1 // not applied since the node keeps logs
	}
	page := LogPage{Logs: []LogEntry{}, Next: max(from, cursor+1), LogsFrom: logsFrom}
	if from > cursor {
		page.Next = from
		return page, nil
	}
	ledger := n.ledger(agent, contract)
	scanned := 0
	err = ledger.Logs(from, func(index uint64, logs []common.Log) error {
		if index > cursor {
			return errPageFull // not applied yet: the page ends at the cursor
		}
		if len(page.Logs) >= limit || scanned >= maxLogScan {
			page.Next, page.More = index, true
			return errPageFull
		}
		scanned++
		var record *Record
		for i, l := range logs {
			if !filter.Match(l) {
				continue
			}
			if record == nil {
				raw, ok, err := ledger.Get(index)
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("logs of ledger record %d, which is missing", index)
				}
				r, err := DecodeRecord(raw)
				if err != nil {
					return fmt.Errorf("ledger record %d: %w", index, err)
				}
				record = &r
			}
			page.Logs = append(page.Logs, LogEntry{Log: l, Index: index, Position: i,
				Tx: record.HashCode, Agent: record.Agent, Timestamp: record.Timestamp})
		}
		return nil
	})
	if err != nil && !errors.Is(err, errPageFull) {
		return LogPage{}, err
	}
	return page, nil
}

// toIndex reads a ledger index from a contract document field.
func toIndex(v any) (uint64, error) {
	if v == nil {
		return 0, nil
	}
	switch n := v.(type) {
	case uint64:
		return n, nil
	case interface{ Int64() (int64, error) }: // json.Number
		i, err := n.Int64()
		if err != nil || i < 0 {
			return 0, fmt.Errorf("contract document: invalid ledger index %v", v)
		}
		return uint64(i), nil
	}
	return 0, fmt.Errorf("contract document: invalid ledger index %v", v)
}
