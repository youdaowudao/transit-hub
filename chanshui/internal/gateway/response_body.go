package gateway

import (
	"fmt"
	"io"
)

const maxResponseBytes = 8 << 20

// Reading beyond the boundary is intentional: EOF exactly at the boundary is
// valid, while a complete JSON prefix followed by excess bytes is not.
type responseReader struct {
	source io.Reader
	left   int
}

func boundedResponseReader(source io.Reader) io.Reader {
	return &responseReader{source: source, left: maxResponseBytes}
}
func (r *responseReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		var sentinel [1]byte
		n, err := r.source.Read(sentinel[:])
		if n > 0 {
			return 0, fmt.Errorf("上游响应超过8MiB限制，内容不完整")
		}
		return 0, err
	}
	if len(p) > r.left {
		p = p[:r.left]
	}
	n, err := r.source.Read(p)
	r.left -= n
	return n, err
}
func readResponseBody(source io.Reader) ([]byte, error) {
	return io.ReadAll(boundedResponseReader(source))
}
