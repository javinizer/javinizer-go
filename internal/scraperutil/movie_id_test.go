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
		{"ABF-342", "abf342", true, false},
		{"ABF-342", "abf00342", true, false},
		{"ABF-342", "118abf342", true, false},
		{"LUXU-1500", "259LUXU-1500", true, false},
		{"IPX-535Z", "ipx535z", true, false},
		{"BF-342", "ABF-342", false, true},
		{"259LUXU-593", "259LUXU-1593", false, true},
		{"DV-959", "MIDV-959", false, true},
		{"IPX-535", "IPX-535Z", false, true},
		{"FC2-PPV-1234567", "fc2ppv1234567", true, false},
		{"060317-439", "060317_439", false, false},
		{"122019_001", "122019_001", true, false},
		{"82", "ADN-823", false, true},
		{"ADN-823", "060317_439", false, true},
		{"h_237nacr00123", "NACR-123", false, false},
		{"FC2-PPV-123", "ABC-123", false, false},
		{"_", "ABC-123", false, false},
		{"", "", false, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.same, SameMovieID(tt.a, tt.b), "SameMovieID(%q, %q)", tt.a, tt.b)
		assert.Equal(t, tt.conflict, MovieIDsConflict(tt.a, tt.b), "MovieIDsConflict(%q, %q)", tt.a, tt.b)
	}
}
