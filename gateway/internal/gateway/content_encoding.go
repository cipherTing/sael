package gateway

import (
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const supportedAcceptEncoding = "gzip, deflate, zstd, identity"

var (
	errUnsupportedContentEncoding = errors.New("unsupported content encoding")
	errInvalidCompressedBody      = errors.New("invalid compressed request body")
)

var zstdDecoderPool = sync.Pool{
	New: func() any {
		dec, err := zstd.NewReader(
			nil,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(8<<20),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxMemory(64<<20),
		)
		if err != nil {
			panic(err)
		}
		return dec
	},
}

func acquireZstdDecoder(r io.Reader) (*zstd.Decoder, error) {
	dec := zstdDecoderPool.Get().(*zstd.Decoder)
	if err := dec.Reset(r); err != nil {
		_ = dec.Reset(nil)
		zstdDecoderPool.Put(dec)
		return nil, err
	}
	return dec, nil
}

func releaseZstdDecoder(dec *zstd.Decoder) {
	if dec == nil {
		return
	}
	_ = dec.Reset(nil)
	zstdDecoderPool.Put(dec)
}

// parseContentEncoding parses all Content-Encoding header lines per RFC 9110.
// It ignores "identity", normalizes "x-gzip" to "gzip", and rejects stacked
// (depth > 1) or unsupported encodings.
func parseContentEncoding(values []string) (string, error) {
	var selected string
	for _, line := range values {
		for part := range strings.SplitSeq(line, ",") {
			token := strings.ToLower(strings.TrimSpace(part))
			if token == "" || token == "identity" {
				continue
			}
			if token == "x-gzip" {
				token = "gzip"
			}
			switch token {
			case "gzip", "deflate", "zstd":
				if selected != "" {
					return "", errUnsupportedContentEncoding
				}
				selected = token
			default:
				return "", errUnsupportedContentEncoding
			}
		}
	}
	return selected, nil
}

func classifyDecompressErr(underlyingErr, decodeErr error) error {
	if errors.Is(decodeErr, errBodyBudgetExceeded) {
		return decodeErr
	}
	var large *http.MaxBytesError
	if errors.As(underlyingErr, &large) {
		return underlyingErr
	}
	if errors.As(decodeErr, &large) {
		return decodeErr
	}
	if underlyingErr != nil {
		return underlyingErr
	}
	return fmt.Errorf("%w: %w", errInvalidCompressedBody, decodeErr)
}

func readDecodedRequestBody(raw io.ReadCloser, encoding string, contentLength, maxBodyBytes int64, budget *bodyBudgetReservation) ([]byte, error) {
	if encoding == "" {
		return readRequestBodyWithBudget(raw, contentLength, maxBodyBytes, budget)
	}
	tracker := &bodyReadTracker{rc: raw}
	var (
		dec        io.Reader
		closeCheck func() error
	)
	switch encoding {
	case "gzip":
		zr, err := gzip.NewReader(tracker)
		if err != nil {
			return nil, classifyDecompressErr(tracker.Err(), err)
		}
		defer func() { _ = zr.Close() }()
		dec = zr
		closeCheck = zr.Close
	case "deflate":
		zr, err := zlib.NewReader(tracker)
		if err != nil {
			return nil, classifyDecompressErr(tracker.Err(), err)
		}
		defer func() { _ = zr.Close() }()
		dec = zr
		closeCheck = zr.Close
	case "zstd":
		zdec, err := acquireZstdDecoder(tracker)
		if err != nil {
			return nil, classifyDecompressErr(tracker.Err(), err)
		}
		defer releaseZstdDecoder(zdec)
		dec = zdec
	default:
		return nil, errUnsupportedContentEncoding
	}

	src := dec
	if maxBodyBytes > 0 {
		src = io.LimitReader(dec, maxBodyBytes+1)
	}
	buf, err := readRequestBodyWithBudget(src, contentLength, maxBodyBytes, budget)
	if err != nil {
		return nil, classifyDecompressErr(tracker.Err(), err)
	}
	if maxBodyBytes > 0 && int64(len(buf)) > maxBodyBytes {
		return nil, &http.MaxBytesError{Limit: maxBodyBytes}
	}
	if closeCheck != nil {
		if err := closeCheck(); err != nil {
			return nil, classifyDecompressErr(tracker.Err(), err)
		}
	}
	return buf, nil
}
