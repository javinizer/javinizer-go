package organizer

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEncodePaths_UNCPrefersPlanSourcePathOverSharedOriginalSource(t *testing.T) {
	sharedInfo := PathEncodingInfo{
		Encoding:       PathEncodingUNC,
		OriginalSource: `\\server\share\dir1\IPX-123-pt1.mp4`,
		Destination:    "",
	}
	plan2 := &OrganizePlan{
		SourcePath:         `//server/share/dir2/IPX-123-pt2.mp4`,
		TargetFile:         "IPX-123-pt2.mp4",
		PreserveSourcePath: true,
	}

	encoded := plan2.EncodePaths(sharedInfo)
	assert.Equal(t, `\\server\share\dir2\IPX-123-pt2.mp4`, encoded.SourcePath)
	assert.Equal(t, `\\server\share\dir2`, encoded.TargetDir)
	assert.Equal(t, `\\server\share\dir2\IPX-123-pt2.mp4`, encoded.TargetPath)
}
