package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
)

const maxResponseBytes = 8 << 20

var errResponseLimit = errors.New("上游响应超过8MiB限制，内容不完整")

func v15ReadError(err error) error {
	switch {
	case errors.Is(err, errResponseLimit):
		return NoAutomaticRetry(err)
	case errors.Is(err, bufio.ErrTooLong):
		return NoAutomaticRetry(errors.New("上游响应流单行超过4MiB限制，已停止读取"))
	}
	return err
}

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
			return 0, errResponseLimit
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
func readResponseBody(ctx context.Context, source io.Reader) ([]byte, error) {
	body, err := io.ReadAll(boundedResponseReader(source))
	if err != nil && UsesHubV15RetryPolicy(ctx) {
		err = v15ReadError(err)
	}
	return body, err
}
