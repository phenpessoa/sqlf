package pgparse

import (
	"bytes"
	"sync"
	"sync/atomic"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// IsPosition reports whether a field holds a source position, which says
// where the user wrote something and not what it means.
func IsPosition(fd protoreflect.FieldDescriptor) bool {
	switch fd.Name() {
	case "location", "stmt_location", "stmt_len", "name_location",
		// Set by the native libpg_query, but not by the WebAssembly build.
		"arg_location", "payload_location", "conninfo_location":
		return fd.Kind() == protoreflect.Int32Kind
	}
	return false
}

// field is one field of an encoded message.
type field struct {
	num    protowire.Number
	typ    protowire.Type
	varint uint64 // value of a varint field
	bytes  []byte // value of any other field; no length prefix
}

func nextField(b []byte) (f field, rest []byte, ok bool) {
	num, typ, n := protowire.ConsumeTag(b)
	if n < 0 {
		return f, nil, false
	}
	b = b[n:]
	f.num, f.typ = num, typ
	switch typ {
	case protowire.VarintType:
		f.varint, n = protowire.ConsumeVarint(b)
	case protowire.BytesType:
		f.bytes, n = protowire.ConsumeBytes(b)
	default:
		if n = protowire.ConsumeFieldValue(num, typ, b); n >= 0 {
			f.bytes = b[:n]
		}
	}
	if n < 0 {
		return f, nil, false
	}
	return f, b[n:], true
}

// messageInfo says how to compare the fields of a message type, indexed by
// field number.
type messageInfo struct {
	fields []fieldInfo
}

type fieldInfo struct {
	position bool
	desc     protoreflect.MessageDescriptor // nil unless the field holds messages
	info     atomic.Pointer[messageInfo]    // info of desc, filled on first use
}

var rawStmtInfo = sync.OnceValue(func() *messageInfo {
	return newMessageInfo((*pg.RawStmt)(nil).ProtoReflect().Descriptor())
})

var messageInfos sync.Map // protoreflect.FullName -> *messageInfo

func newMessageInfo(md protoreflect.MessageDescriptor) *messageInfo {
	if mi, ok := messageInfos.Load(md.FullName()); ok {
		return mi.(*messageInfo)
	}
	fds := md.Fields()
	size := protowire.Number(0)
	for i := range fds.Len() {
		size = max(size, fds.Get(i).Number()+1)
	}
	mi := &messageInfo{fields: make([]fieldInfo, size)}
	for i := range fds.Len() {
		fd := fds.Get(i)
		f := &mi.fields[fd.Number()]
		f.position = IsPosition(fd)
		f.desc = fd.Message()
	}
	actual, _ := messageInfos.LoadOrStore(md.FullName(), mi)
	return actual.(*messageInfo)
}

func (f *fieldInfo) message() *messageInfo {
	mi := f.info.Load()
	if mi == nil {
		mi = newMessageInfo(f.desc)
		f.info.Store(mi)
	}
	return mi
}

func (m *messageInfo) field(num protowire.Number) *fieldInfo {
	if int(num) < len(m.fields) {
		return &m.fields[num]
	}
	return nil
}

// nextMeaningful returns the next field of b that is not a position. A nil
// info means an unknown field.
func (m *messageInfo) nextMeaningful(b []byte) (f field, info *fieldInfo, rest []byte, done, ok bool) {
	for len(b) > 0 {
		if f, b, ok = nextField(b); !ok {
			return f, nil, nil, false, false
		}
		if info = m.field(f.num); info == nil || !info.position {
			return f, info, b, false, true
		}
	}
	return f, nil, nil, true, true
}

// sameMessage reports whether two messages of the same type, written by the
// same encoder, are equal apart from position fields. The encoder writes
// fields in a fixed order and leaves zero values out, so walking both sides
// in step is enough. A false result may also mean malformed input.
func sameMessage(m *messageInfo, a, b []byte) bool {
	for {
		fa, info, restA, doneA, okA := m.nextMeaningful(a)
		fb, _, restB, doneB, okB := m.nextMeaningful(b)
		if !okA || !okB || doneA != doneB {
			return false
		}
		if doneA {
			return true
		}
		if fa.num != fb.num || fa.typ != fb.typ || fa.varint != fb.varint {
			return false
		}
		if info != nil && info.desc != nil && fa.typ == protowire.BytesType {
			if !sameMessage(info.message(), fa.bytes, fb.bytes) {
				return false
			}
		} else if !bytes.Equal(fa.bytes, fb.bytes) {
			return false
		}
		a, b = restA, restB
	}
}
