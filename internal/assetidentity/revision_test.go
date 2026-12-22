package assetidentity

import (
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestAssetIdentity(t *testing.T) {
	a, b := FromBytes([]byte("poster-a")), FromBytes([]byte("poster-b"))
	require.True(t, a == FromBytes([]byte("poster-a")) && a.Fingerprint != b.Fingerprint && a.Revision < 1<<53)
	require.True(t, ValidFingerprint("") && ValidFingerprint(a.Fingerprint) && !ValidFingerprint("short") && !ValidFingerprint("zz"+strings.Repeat("0", 62)))
	for _, fn := range []func() error{
		func() error { _, e := Measure(nil, "/p"); return e },
		func() error { _, e := Measure(afero.NewMemMapFs(), "/p"); return e },
		func() error { _, e := MeasureReader(nil); return e },
		func() error { _, e := MeasureReader(errReader{}); return e },
		func() error { _, e := NormalizeFingerprint(""); return e },
		func() error { _, e := NormalizeFingerprint("bad"); return e },
	} {
		require.Error(t, fn())
	}
	id, err := MeasureReader(strings.NewReader("poster"))
	require.NoError(t, err)
	norm, err := NormalizeFingerprint("  " + strings.ToUpper(id.Fingerprint) + "  ")
	require.True(t, err == nil && norm == id.Fingerprint)
	SetHeaders(nil, id)
	rec := httptest.NewRecorder()
	SetHeaders(rec, AssetRevision{})
	require.Empty(t, rec.Header())
	SetHeaders(rec, id)
	require.True(t, rec.Header().Get(FingerprintHeader) == id.Fingerprint && rec.Header().Get(RevisionHeader) == strconv.FormatUint(id.Revision, 10))
}
