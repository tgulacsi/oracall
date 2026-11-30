// SPDX-License-Identifier: AGPL-3.0-or-later

// Package lob transfers protobuf messages with top-level Oracle LOB fields over ttrpc.
package lob

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

//go:embed frame.proto
var FrameProto []byte

const ChunkSize = 1 << 20

type Sender func(*Frame) error
type Receiver func() (*Frame, error)

// SendReader sends one named LOB. The callback must consume each frame before returning.
func SendReader(send Sender, parameter string, r io.Reader) error {
	buf := make([]byte, ChunkSize)
	for {
		n, err := io.ReadFull(r, buf)
		if n != 0 {
			if sendErr := send(&Frame{Part: &Frame_Chunk{Chunk: &Chunk{Parameter: parameter, Data: buf[:n]}}}); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func lobFields(m protoreflect.Message) []protoreflect.FieldDescriptor {
	var lobs []protoreflect.FieldDescriptor
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		if proto.GetExtension(f.Options(), E_Chunked) == true {
			lobs = append(lobs, f)
		}
	}
	return lobs
}

// SendMessage sends the scalar header, named LOB chunks and the end marker.
// The generated field options identify the LOBs for this direction.
func SendMessage(send Sender, msg proto.Message) error {
	m := msg.ProtoReflect()
	header := m.New()
	fields := lobFields(m)
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if proto.GetExtension(f.Options(), E_Chunked) != true {
			header.Set(f, v)
		}
		return true
	})
	header.SetUnknown(m.GetUnknown())
	data, err := proto.Marshal(header.Interface())
	if err != nil {
		return err
	}
	if err = send(&Frame{Part: &Frame_Header{Header: data}}); err != nil {
		return err
	}
	for _, f := range fields {
		name := string(f.Name())
		if !m.Has(f) {
			continue
		}
		var reader io.Reader
		if f.Kind() == protoreflect.StringKind {
			reader = strings.NewReader(m.Get(f).String())
		} else {
			reader = bytes.NewReader(m.Get(f).Bytes())
		}
		if err := SendReader(send, name, reader); err != nil {
			return err
		}
	}
	return send(&Frame{Part: &Frame_End{End: true}})
}

// ReceiveMessage reconstructs one typed message. EOF before a header means
// the stream ended. EOF inside a logical message means the transfer was truncated.
func ReceiveMessage(recv Receiver, dst proto.Message) error {
	frame, err := recv()
	if err != nil {
		return err
	}
	h, ok := frame.GetPart().(*Frame_Header)
	if !ok {
		return errors.New("expected LOB header")
	}
	if err = proto.Unmarshal(h.Header, dst); err != nil {
		return err
	}
	m := dst.ProtoReflect()
	fields := make(map[string]protoreflect.FieldDescriptor)
	text := make(map[string]*strings.Builder)
	for _, f := range lobFields(m) {
		name := string(f.Name())
		if m.Has(f) {
			return fmt.Errorf("inline LOB %q in header", name)
		}
		fields[name] = f
	}
	for {
		frame, err = recv()
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}
		switch p := frame.GetPart().(type) {
		case *Frame_Chunk:
			c := p.Chunk
			f := fields[c.GetParameter()]
			if f == nil || len(c.GetData()) > ChunkSize {
				return fmt.Errorf("invalid LOB chunk for %q (%d bytes)", c.GetParameter(), len(c.GetData()))
			}
			if f.Kind() == protoreflect.BytesKind {
				m.Set(f, protoreflect.ValueOfBytes(append(m.Get(f).Bytes(), c.Data...)))
			} else {
				b := text[c.Parameter]
				if b == nil {
					b = new(strings.Builder)
					text[c.Parameter] = b
				}
				b.Write(c.Data)
			}
		case *Frame_End:
			if !p.End {
				return errors.New("invalid LOB end marker")
			}
			for name, b := range text {
				s := b.String()
				if !utf8.ValidString(s) {
					return fmt.Errorf("invalid UTF-8 in CLOB %q", name)
				}
				m.Set(fields[name], protoreflect.ValueOfString(s))
			}
			return nil
		default:
			return errors.New("expected LOB chunk or end marker")
		}
	}
}

// Stream is the bidirectional stream exposed by a generated Chunked RPC.
type Stream interface {
	Send(*Frame) error
	Recv() (*Frame, error)
	CloseSend() error
}

// Call exchanges one logical request and one logical response and checks
// the final RPC status. For cursor results, use ReceiveMessage in a loop.
func Call(stream Stream, input, output proto.Message) error {
	if err := SendMessage(stream.Send, input); err != nil {
		return err
	}
	if err := stream.CloseSend(); err != nil {
		return err
	}
	if err := ReceiveMessage(stream.Recv, output); err != nil {
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	if _, err := stream.Recv(); err != io.EOF {
		if err == nil {
			return errors.New("unexpected extra LOB response")
		}
		return err
	}
	return nil
}
