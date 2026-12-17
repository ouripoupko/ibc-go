package common

import (
	"encoding/binary"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/ethereum/go-ethereum/accounts/abi"
	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
)

// Log is a contract event: what a contract emitted (Solidity's emit, the
// EVM's LOG0..LOG4) during a record that succeeded. A record that fails
// leaves none, as on Ethereum.
//
// Logs are not part of the state root: they are derived from the ledger, so
// replaying it gives them again.
type Log struct {
	Address ethcommon.Address `json:"address"` // the contract that emitted it
	Topics  []ethcommon.Hash  `json:"topics"`
	Data    hexutil.Bytes     `json:"data"`

	// A user's node fills these from the source's ABIs (ABISet.DecodeLog);
	// they are not stored.
	Event     string         `json:"event,omitempty"`     // the event's name
	Signature string         `json:"signature,omitempty"` // e.g. Transfer(address,address,uint256)
	Args      map[string]any `json:"args,omitempty"`      // by argument name, or position for an unnamed one
}

// logsOf converts the EVM's logs, in the order they were emitted.
func logsOf(logs []*types.Log) []Log {
	if len(logs) == 0 {
		return nil
	}
	out := make([]Log, len(logs))
	for i, l := range logs {
		out[i] = Log{Address: l.Address, Topics: slices.Clone(l.Topics), Data: slices.Clone(l.Data)}
	}
	return out
}

// LogSink keeps the logs of the record at a ledger index. State calls it
// before it advances its cursor past that record, so a record applied again
// after a crash writes the same logs again.
type LogSink func(index uint64, logs []Log) error

// The logs of a contract's ledger: prefix + 'l' + big-endian index holds the
// logs of the record at that index, as a JSON array. Only records that
// emitted logs have an entry.

func (l *ContractLedger) logsKey(index uint64) []byte {
	return binary.BigEndian.AppendUint64(append(slices.Clone(l.prefix), 'l'), index)
}

// PutLogs keeps the logs of the record at index, replacing what was there.
func (l *ContractLedger) PutLogs(index uint64, logs []Log) error {
	raw, err := json.Marshal(logs)
	if err != nil {
		return err
	}
	return l.db.Put(l.logsKey(index), raw)
}

// Logs calls fn, in index order, with the logs of every record with
// index >= from that emitted some. It stops at the first error fn returns.
func (l *ContractLedger) Logs(from uint64, fn func(index uint64, logs []Log) error) error {
	if from == 0 {
		from = 1
	}
	logsPrefix := append(slices.Clone(l.prefix), 'l')
	it := l.db.NewIterator(logsPrefix, binary.BigEndian.AppendUint64(nil, from))
	defer it.Release()
	for it.Next() {
		index := binary.BigEndian.Uint64(it.Key()[len(logsPrefix):])
		var logs []Log
		if err := json.Unmarshal(it.Value(), &logs); err != nil {
			return err
		}
		if err := fn(index, logs); err != nil {
			return err
		}
	}
	return it.Error()
}

// Event finds an event of the source by its signature
// ("Transfer(address,address,uint256)"), or by its name if only one event of
// the source has that name, and returns its topic: the first topic of its
// logs.
func (s *ABISet) Event(nameOrSignature string) (ethcommon.Hash, bool) {
	var found *abi.Event
	for _, a := range s.contracts {
		for _, e := range a.Events {
			if e.Anonymous || (e.Sig != nameOrSignature && e.RawName != nameOrSignature) {
				continue
			}
			if found != nil && found.ID != e.ID {
				return ethcommon.Hash{}, false // several events of that name: name it by its signature
			}
			found = &e
		}
	}
	if found == nil {
		return ethcommon.Hash{}, false
	}
	return found.ID, true
}

// DecodeLog returns a copy of l with its event, signature and arguments, if
// a contract of the source declares an event whose topic is l's first topic,
// and no other event of the source with that topic reads it differently (an
// argument indexed in one and not in the other). Otherwise it returns l as it
// is. An indexed argument of a dynamic type (string, bytes, an array, a
// struct) is kept by the EVM only as its hash: its value is that hash, hex.
func (s *ABISet) DecodeLog(l Log) Log {
	if s == nil || len(l.Topics) == 0 {
		return l
	}
	var event *abi.Event
	for _, a := range s.contracts {
		for _, e := range a.Events {
			if e.Anonymous || e.ID != l.Topics[0] {
				continue
			}
			if event != nil && indexing(*event) != indexing(e) {
				return l // ambiguous
			}
			event = &e
		}
	}
	if event == nil {
		return l
	}
	args, ok := decodeEvent(*event, l.Topics[1:], l.Data)
	if !ok {
		return l
	}
	l.Event, l.Signature, l.Args = event.RawName, event.Sig, args
	return l
}

// indexing describes an event's arguments: their types, and which are
// indexed. Two events with the same signature and the same indexing decode
// alike.
func indexing(e abi.Event) string {
	s := e.Sig
	for _, in := range e.Inputs {
		if in.Indexed {
			s += "i"
		} else {
			s += "-"
		}
	}
	return s
}

func decodeEvent(e abi.Event, topics []ethcommon.Hash, data []byte) (map[string]any, bool) {
	args := make(map[string]any, len(e.Inputs))
	values, err := e.Inputs.NonIndexed().Unpack(data)
	if err != nil {
		return nil, false
	}
	t, v := 0, 0
	for i, in := range e.Inputs {
		key := argumentKey(in, i)
		if !in.Indexed {
			args[key] = toJSON(in.Type, reflect.ValueOf(values[v]))
			v++
			continue
		}
		if t >= len(topics) {
			return nil, false
		}
		topic := topics[t]
		t++
		if !isValueType(in.Type) {
			args[key] = topic.Hex()
			continue
		}
		word, err := abi.Arguments{{Type: in.Type}}.Unpack(topic[:])
		if err != nil {
			return nil, false
		}
		args[key] = toJSON(in.Type, reflect.ValueOf(word[0]))
	}
	if t != len(topics) {
		return nil, false
	}
	return args, true
}

// isValueType reports whether an indexed argument of type t is kept as its
// value: a topic holds one ABI word. Other types are kept as their hash.
func isValueType(t abi.Type) bool {
	switch t.T {
	case abi.IntTy, abi.UintTy, abi.BoolTy, abi.AddressTy, abi.FixedBytesTy, abi.FunctionTy, abi.HashTy:
		return true
	}
	return false
}
