package scraperutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSameMovieIDAndConflict(t *testing.T) {
	tests := []struct {
		a, b           string
		same, conflict bool
	}{
		// Same title written differently.
		{"ABF-342", "abf342", true, false},
		{"ABF-342", "abf00342", true, false},
		{"ABF-342", "118abf342", true, false},
		{"LUXU-1500", "259LUXU-1500", true, false},
		{"IPX-535Z", "ipx535z", true, false},
		{"IPX-535HD", "ipx00535hd", true, false},
		{"START-276-V", "1start276v", true, false},
		{"T28-001", "T28-1", true, false},
		{"T28-623", "55t2800623", true, false},
		{"NACR-123", "h_237nacr00123", true, false},
		{"FC2-PPV-1234567", "fc2ppv1234567", true, false},
		{"122019_001", "122019_001", true, false},
		{"ABC-000", "abc00000", true, false},
		// Different titles.
		{"BF-342", "ABF-342", false, true},
		{"259LUXU-593", "259LUXU-1593", false, true},
		{"259LUXU-1500", "300LUXU-1500", false, true},
		{"DV-959", "MIDV-959", false, true},
		{"IPX-535", "IPX-535Z", false, true},
		{"IPX-535", "IPX-535AI", false, true},
		{"T28-623", "T-28623", false, true},
		{"T28-12", "T2-812", false, true},
		{"82", "ADN-823", false, true},
		{"FC2-PPV-123", "ADN-823", false, true},
		{"ADN-823", "060317_439", false, true},
		// Two IDs of other shapes are never judged a conflict.
		{"060317-439", "060317_439", false, false},
		{"FC2-PPV-123", "FC2-PPV-124", false, false},
		{"", "ABC-123", false, false},
		{"", "", false, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.same, SameMovieID(tt.a, tt.b), "SameMovieID(%q, %q)", tt.a, tt.b)
		assert.Equal(t, tt.same, SameMovieID(tt.b, tt.a), "SameMovieID(%q, %q)", tt.b, tt.a)
		assert.Equal(t, tt.conflict, MovieIDsConflict(tt.a, tt.b), "MovieIDsConflict(%q, %q)", tt.a, tt.b)
		assert.Equal(t, tt.conflict, MovieIDsConflict(tt.b, tt.a), "MovieIDsConflict(%q, %q)", tt.b, tt.a)
	}
}
