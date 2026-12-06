package models

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
)

// ActressCastVersion hashes the cast in stable identity order for edit admission.
func ActressCastVersion(actresses []Actress) string {
	ordered := append([]Actress(nil), actresses...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].ID != ordered[j].ID {
			return ordered[i].ID < ordered[j].ID
		}
		return actressCastVersionKey(ordered[i]) < actressCastVersionKey(ordered[j])
	})
	h := sha256.New()
	for _, actress := range ordered {
		_, _ = fmt.Fprintf(h, "%s\n", actressCastVersionKey(actress))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func actressCastVersionKey(actress Actress) string {
	return fmt.Sprintf("%d\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%t\x00%s",
		actress.ID, actress.DMMID, actress.FirstName, actress.LastName, actress.JapaneseName, actress.ThumbURL, actress.Aliases, actress.NameKey, actress.Verified, actress.Origin)
}
