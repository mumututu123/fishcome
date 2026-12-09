package mesh

import (
	"encoding/binary"
	"fmt"
	"io"
)

const MaxFrameSize = 16 * 1024 * 1024

type Kind uint8

const (
	KindHello Kind = iota + 1
	KindDelta
	KindPullReq
	KindPullResp
	KindHeartbeat
	KindPeerList
	KindAck
	KindPing
	KindHave
	KindSync
)

type Frame struct {
	Kind    Kind
	Payload []byte
}

func ReadFrame(r io.Reader) (Frame, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return Frame{}, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size < 1 || size > MaxFrameSize {
		return Frame{}, fmt.Errorf("mesh: invalid frame length %d", size)
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(r, data); err != nil {
		return Frame{}, err
	}
	return Frame{Kind: Kind(data[0]), Payload: data[1:]}, nil
}

func WriteFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxFrameSize-1 {
		return fmt.Errorf("mesh: frame exceeds %d bytes", MaxFrameSize)
	}
	var header [5]byte
	binary.BigEndian.PutUint32(header[:4], uint32(len(f.Payload)+1))
	header[4] = byte(f.Kind)
	if err := writeFull(w, header[:]); err != nil {
		return err
	}
	return writeFull(w, f.Payload)
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) != 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
