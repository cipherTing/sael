package gateway

import (
	"bytes"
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

var (
	gzipReaderPool  sync.Pool
	zlibReaderPool  sync.Pool
	emptyGzipStream = func() []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_ = w.Close()
		return b.Bytes()
	}()
	emptyZlibStream = func() []byte {
		var b bytes.Buffer
		w := zlib.NewWriter(&b)
		_ = w.Close()
		return b.Bytes()
	}()
)

func acquireGzipReader(r io.Reader) (*gzip.Reader, error) {
	if v := gzipReaderPool.Get(); v != nil {
		zr := v.(*gzip.Reader)
		if err := zr.Reset(r); err != nil {
			// Discard on reset error so zr cannot retain a reference to r.
			return nil, err
		}
		return zr, nil
	}
	return gzip.NewReader(r)
}

func releaseGzipReader(zr *gzip.Reader) {
	if zr == nil {
		return
	}
	_ = zr.Close()
	if zr.Reset(bytes.NewReader(emptyGzipStream)) == nil {
		gzipReaderPool.Put(zr)
	}
}

func acquireZlibReader(r io.Reader) (io.ReadCloser, error) {
	if v := zlibReaderPool.Get(); v != nil {
		zr := v.(io.ReadCloser)
		if err := zr.(zlib.Resetter).Reset(r, nil); err != nil {
			return nil, err
		}
		return zr, nil
	}
	return zlib.NewReader(r)
}

func releaseZlibReader(zr io.ReadCloser) {
	if zr == nil {
		return
	}
	_ = zr.Close()
	if resetter, ok := zr.(zlib.Resetter); ok && resetter.Reset(bytes.NewReader(emptyZlibStream), nil) == nil {
		zlibReaderPool.Put(zr)
	}
}

// decodedCapacityHint estimates the decompressed size of a compressed request
// body (~4x typical JSON compression ratio), clamped safely to maxBodyBytes and
// any tight in-flight body memory budget so heuristic sizing never triggers a
// false budget rejection when the actual decompressed payload fits.
func decodedCapacityHint(contentLength, maxBodyBytes int64, budget *bodyBudgetReservation) int64 {
	if contentLength <= 0 {
		return contentLength
	}
	var hint int64
	if maxBodyBytes > 0 && contentLength > maxBodyBytes/4 {
		hint = maxBodyBytes
	} else if contentLength > (1<<62)/4 {
		hint = bodyStage3MaxPrealloc
	} else {
		hint = contentLength * 4
	}
	if budget != nil {
		if rem := budget.remaining(); rem >= 0 {
			// Leave room for the +1 EOF probe byte added by readRequestBodyWithBudget.
			if rem <= 1 {
				return 0
			}
			if hint > rem-1 {
				hint = rem - 1
			}
		}
	}
	return hint
}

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
		zr, err := acquireGzipReader(tracker)
		if err != nil {
			return nil, classifyDecompressErr(tracker.Err(), err)
		}
		defer releaseGzipReader(zr)
		dec = zr
		closeCheck = zr.Close
	case "deflate":
		zr, err := acquireZlibReader(tracker)
		if err != nil {
			return nil, classifyDecompressErr(tracker.Err(), err)
		}
		defer releaseZlibReader(zr)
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
	buf, err := readRequestBodyWithBudget(src, decodedCapacityHint(contentLength, maxBodyBytes, budget), maxBodyBytes, budget)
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
