package scraperutil

import (
	"errors"
	"net/http"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"
)

func TestDecodeHTMLResponse(t *testing.T) {
	for _, tc := range []struct{ name, contentType, body, want string }{
		{"empty", "text/html; charset=UTF-16LE", "", ""},
		{"successful decoding preserves whitespace", "text/html; charset=UTF-8", "  影\n", "  影\n"},
		{"declared legacy charset", "text/html; charset=Shift_JIS", "\x83\x65\x83\x58\x83\x67", "テスト"},
		{"truncated character is replacement data", "text/html; charset=Shift_JIS", "\x83\x65\x82", "テ�"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{"Content-Type": {tc.contentType}}
			resp := (&resty.Response{RawResponse: &http.Response{Header: header}}).SetBody([]byte(tc.body))
			require.Equal(t, tc.want, DecodeHTMLResponse(resp))
		})
	}
}

type failingHTMLTransformer struct{ transform.NopResetter }

func (failingHTMLTransformer) Transform(_, _ []byte, _ bool) (int, int, error) {
	return 0, 0, errors.New("synthetic decode error")
}

type failingHTMLEncoding struct{}

func (failingHTMLEncoding) NewDecoder() *encoding.Decoder {
	return &encoding.Decoder{Transformer: failingHTMLTransformer{}}
}

func (failingHTMLEncoding) NewEncoder() *encoding.Encoder {
	return encoding.Nop.NewEncoder()
}

func TestDecodeHTMLResponse_DecoderErrorFallback(t *testing.T) {
	orig := determineHTMLEncoding
	t.Cleanup(func() { determineHTMLEncoding = orig })
	determineHTMLEncoding = func([]byte, string) (encoding.Encoding, string, bool) {
		return failingHTMLEncoding{}, "synthetic", true
	}

	header := http.Header{"Content-Type": {"text/html; charset=utf-8"}}
	resp := (&resty.Response{RawResponse: &http.Response{Header: header}}).SetBody([]byte("raw-fallback"))
	require.Equal(t, "raw-fallback", DecodeHTMLResponse(resp))
}
