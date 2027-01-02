package scraperutil

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var movieIDSpec = []struct {
	a, b string
	want MovieIDMatch
}{
	{"ABF-342", "abf342", MovieIDExact}, {"ABF-342", "abf00342", MovieIDExact},
	{"SQTE-386", "sqte00386", MovieIDExact}, {"IPX-535Z", "ipx535z", MovieIDExact},
	{"IPX-535HD", "ipx00535hd", MovieIDExact}, {"T28-001", "T28-1", MovieIDExact},
	{"T28-623", "t2800623", MovieIDExact}, {"ABC-000", "abc00000", MovieIDExact},
	{"122019_001", "122019_001", MovieIDExact}, {"FC2-PPV-1234567", "fc2ppv1234567", MovieIDExact},
	{"IPX-535H", "IPX-535HD", MovieIDExact}, {"IPX-535H", "ipx00535hd", MovieIDExact},
	{"T28-123", "t28123", MovieIDExact}, {"T-28123", "t28123", MovieIDExact},
	{"ABF-342", "118abf342", MovieIDPrefixMissing}, {"ABF-342", "118abf00342", MovieIDPrefixMissing},
	{"LUXU-1500", "259LUXU-1500", MovieIDPrefixMissing}, {"STARS-138", "1stars00138", MovieIDPrefixMissing},
	{"START-276-V", "1start276v", MovieIDPrefixMissing}, {"T28-623", "55t2800623", MovieIDPrefixMissing},
	{"T28-123", "9t28123", MovieIDPrefixMissing}, {"NACR-123", "h_237nacr00123", MovieIDPrefixMissing},
	{"BF-342", "ABF-342", MovieIDConflict}, {"PX-535", "IPX-535", MovieIDConflict},
	{"DV-959", "MIDV-959", MovieIDConflict}, {"259LUXU-593", "259LUXU-1593", MovieIDConflict},
	{"259LUXU-1500", "300LUXU-1500", MovieIDConflict}, {"T28-623", "T-28623", MovieIDConflict},
	{"T28-12", "T2-812", MovieIDConflict}, {"82", "ADN-823", MovieIDConflict},
	{"FC2-PPV-123", "ADN-823", MovieIDConflict}, {"ADN-823", "060317_439", MovieIDConflict},
	{"ABC-123", "abc", MovieIDConflict}, {"ABC", "abc123", MovieIDConflict},
	{"IPX-535", "IPX-535Z", MovieIDSuffixDiffers}, {"IPX-535", "IPX-535AI", MovieIDSuffixDiffers},
	{"IPX-535", "IPX-535H", MovieIDSuffixDiffers}, {"IPX-535", "IPX-535HD", MovieIDSuffixDiffers},
	{"START-276", "START-276-V", MovieIDSuffixDiffers}, {"RD-245", "149rd245r", MovieIDSuffixDiffers},
	{"MIAD-226", "miad226a", MovieIDSuffixDiffers}, {"RD-246", "149rd245r", MovieIDConflict},
	{"259LUXU-1500", "300LUXU-1500Z", MovieIDConflict}, {"060317-439", "060317_439", MovieIDUnknown},
	{"FC2-PPV-1234567", "FC2-1234567", MovieIDExact}, {"PPV-1234567", "FC2-1234567", MovieIDExact},
	{"FC2PPV_1234567", "FC2-PPV-1234567", MovieIDExact}, {"FC2-PPV-0012345", "FC2-12345", MovieIDExact},
	{"FC2-PPV-1234567", "FC2-1234568", MovieIDConflict}, {"FC2-PPV-1234567", "FC2-PPV-1234568", MovieIDConflict},
	{"PPV-123", "FC2-123", MovieIDConflict}, {"PPV-12345", "ABC-12345", MovieIDConflict},
	{"FC2-PPV-123", "FC2-PPV-124", MovieIDUnknown}, {"", "ABC-123", MovieIDUnknown}, {"", "", MovieIDUnknown},
}

func TestMatchMovieIDSpec(t *testing.T) {
	for _, tt := range movieIDSpec {
		assert.Equal(t, tt.want, MatchMovieID(tt.a, tt.b), "%q/%q", tt.a, tt.b)
		assert.Equal(t, tt.want, MatchMovieID(tt.b, tt.a), "%q/%q", tt.b, tt.a)
		assert.Equal(t, tt.want >= MovieIDPrefixMissing, SameMovieID(tt.a, tt.b))
		assert.Equal(t, tt.want == MovieIDConflict, MovieIDsConflict(tt.a, tt.b))
	}
}

var fuzzSuffixes = []string{"", "z", "e", "h", "ai", "v"}

func FuzzMatchMovieIDSpellings(f *testing.F) {
	f.Add("abf", uint32(342), uint8(0), uint8(0))
	f.Add("ipx", uint32(535), uint8(3), uint8(1))
	f.Add("luxu", uint32(1500), uint8(5), uint8(2))
	f.Fuzz(func(t *testing.T, series string, number uint32, suffix, letter uint8) {
		letters := strings.ToLower(series)
		if len(letters) < 2 || len(letters) > 6 || strings.Trim(letters, "abcdefghijklmnopqrstuvwxyz") != "" {
			return
		}
		num, suf := int(number%99999)+1, fuzzSuffixes[int(suffix)%len(fuzzSuffixes)]
		display := fmt.Sprintf("%s-%03d%s", strings.ToUpper(letters), num, strings.ToUpper(suf))
		for _, spelling := range []string{
			fmt.Sprintf("%s%d%s", letters, num, suf),
			fmt.Sprintf("%s%05d%s", letters, num, suf),
			fmt.Sprintf("%s_%d_%s", letters, num, suf),
			fmt.Sprintf("%s %03d %s", strings.ToUpper(letters), num, suf),
		} {
			if got := MatchMovieID(display, strings.TrimRight(spelling, "_ ")); got != MovieIDExact {
				t.Fatalf("MatchMovieID(%q, %q) = %d", display, spelling, got)
			}
		}
		if got := MatchMovieID(display, fmt.Sprintf("118%s%05d%s", letters, num, suf)); got != MovieIDPrefixMissing {
			t.Fatalf("prefixed %q = %d", display, got)
		}
		other := string(rune('a' + (int(letters[0]-'a')+1+int(letter)%25)%26))
		for _, changed := range []string{
			fmt.Sprintf("%s-%d%s", other+letters[1:], num, suf),
			fmt.Sprintf("%s-%d%s", other+letters, num, suf),
			fmt.Sprintf("%s-%d%s", letters, num+1+int(letter), suf),
			fmt.Sprintf("%s-%d%d%s", letters, int(letter)%9+1, num, suf),
		} {
			if got := MatchMovieID(display, changed); got != MovieIDConflict {
				t.Fatalf("MatchMovieID(%q, %q) = %d", display, changed, got)
			}
		}
		otherSuf := "z"
		if suf != "" {
			otherSuf = ""
		}
		if got := MatchMovieID(display, fmt.Sprintf("%s-%d%s", letters, num, otherSuf)); got != MovieIDSuffixDiffers {
			t.Fatalf("suffix differs %q = %d", display, got)
		}
	})
}

func FuzzMatchMovieIDSymmetric(f *testing.F) {
	for _, tt := range movieIDSpec {
		f.Add(tt.a, tt.b)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if ab, ba := MatchMovieID(a, b), MatchMovieID(b, a); ab != ba {
			t.Fatalf("MatchMovieID(%q, %q) = %d != %d", a, b, ab, ba)
		}
		if unlabeledKey(a) != "" && MatchMovieID(a, a) != MovieIDExact {
			t.Fatalf("MatchMovieID(%q, self) = %d", a, MatchMovieID(a, a))
		}
	})
}

func TestMovieIDPicker(t *testing.T) {
	type offer struct{ value, id string }
	for _, tt := range []struct {
		want   string
		offers []offer
		pick   string
	}{
		{"259LUXU-1500", []offer{{"a", "LUXU-1500"}, {"b", "259LUXU-1500"}}, "b"},
		{"ABF-342", []offer{{"a", "118abf00342"}, {"b", "ABF-342"}}, "b"},
		{"ABF-342", []offer{{"a", "BF-342"}, {"b", "118abf00342"}}, "b"},
		{"LUXU-1500", []offer{{"a", "259LUXU-1500"}, {"b", "300LUXU-1500"}}, ""},
		{"ABF-342", []offer{{"a", "ABF-342"}, {"b", "abf00342"}}, "a"},
		{"LUXU-1500", []offer{{"a", "259LUXU-1500"}, {"b", "300LUXU-1500"}, {"c", "LUXU-1500"}}, "c"},
		{"BF-342", []offer{{"a", "ABF-342"}, {"b", "BF-3420"}}, ""},
		{"060317-439", []offer{{"a", "060317_439"}}, ""},
		{"FC2-PPV-1234567", []offer{{"a", "FC2-1234568"}, {"b", "FC2-1234567"}}, "b"},
		{"IPX-535", []offer{{"a", "IPX-535Z"}, {"b", "149ipx535r"}}, ""},
	} {
		p := NewMovieIDPicker(tt.want)
		for _, o := range tt.offers {
			p.Offer(o.value, o.id)
		}
		got, ok := p.Pick()
		assert.Equal(t, tt.pick, got)
		assert.Equal(t, tt.pick != "", ok)
	}
}
