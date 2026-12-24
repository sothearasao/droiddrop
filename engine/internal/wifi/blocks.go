package wifi

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
)

const blockSize = 256 << 10

// blockWriter sends data in blocks, each compressed only if that helps. A
// block is its real length and its length as sent, both 4 bytes big-endian,
// and then the data. Equal lengths mean it is not compressed.
type blockWriter struct {
	z    *flate.Writer
	out  bytes.Buffer
	poor int // blocks in a row that did not shrink
}

func newBlockWriter() *blockWriter {
	z, _ := flate.NewWriter(io.Discard, flate.BestSpeed)
	return &blockWriter{z: z}
}

// reset is called for each file, since the next one may be a different kind.
func (b *blockWriter) reset() { b.poor = 0 }

func (b *blockWriter) write(w io.Writer, p []byte) error {
	data := p
	// Photos, video and the like never shrink, so after a few tries this only
	// looks at every 16th block in case that changes.
	if len(p) > 128 && (b.poor < 4 || b.poor%16 == 0) {
		b.out.Reset()
		b.z.Reset(&b.out)
		b.z.Write(p)
		b.z.Close()
		if b.out.Len() < len(p)*95/100 {
			data = b.out.Bytes()
			b.poor = -1
		}
	}
	b.poor++
	var h [8]byte
	binary.BigEndian.PutUint32(h[:4], uint32(len(p)))
	binary.BigEndian.PutUint32(h[4:], uint32(len(data)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}
