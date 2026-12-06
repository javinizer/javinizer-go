package r18dev

import (
	"encoding/json"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/remasterid"
)

func cidMatchesRemasterEvidence(contentID, queryID, marker, series, dvdID string) bool {
	if _, unresolved := remasterid.UnprovenT28CIDNumber(contentID); unresolved && !remasterid.IsRawCIDShape(queryID) {
		return remasterid.DisplayIDsMatch(dvdID, queryID) && remasterid.RawDisplayMatchesCID(contentID, dvdID)
	}
	return cidMatchesRemasterQuery(contentID, queryID, marker, series)
}

func classifyRemaster(id string) (foldedMarker string, series string) {
	tail, ok := remasterid.ParseTail(id)
	if !ok {
		return "", ""
	}
	return tail.FoldedMarker(), tail.Series
}

func cidMatchesMarker(contentID, foldedMarker, series string) bool {
	if !cidCarriesMarker(contentID, foldedMarker) {
		return false
	}
	return remasterid.AnchoredCIDSeriesMatches(remasterid.StripRentalSuffix(contentID), series)
}

func cidCarriesMarker(contentID, foldedMarker string) bool {
	c := remasterid.CompactAlnum(contentID)
	switch foldedMarker {
	case "ai":
		return strings.HasSuffix(c, "ai")
	case "h":
		return strings.HasSuffix(c, "h") || strings.HasSuffix(c, "hd")
	}
	return false
}

func remasterDisplaySpellings(id string) []string {
	tail, ok := remasterid.ParseTail(id)
	if !ok {
		return nil
	}
	displayMarker := "hd"
	if tail.Marker == "ai" {
		displayMarker = "ai"
	}
	return []string{tail.Series + "-" + tail.Number + tail.Suffix + "-" + displayMarker}
}

func remasterContentIDCandidates(id string) []string {
	candidates := r18devdump.ContentIDCandidatesWithMarker(id)
	if remasterid.IsRawCIDShape(id) || remasterid.HasSeparator(strings.TrimSpace(id)) {
		return candidates
	}
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		seen[candidate] = true
	}
	for _, candidate := range r18devdump.ContentIDCandidatesWithMarker(remasterid.CanonicalDisplayID(id)) {
		if !seen[candidate] {
			seen[candidate] = true
			candidates = append(candidates, candidate)
		}
	}
	return candidates
}

func cidMatchesRemasterQuery(contentID, queryID, marker, series string) bool {
	if !cidMatchesMarker(contentID, marker, series) {
		return false
	}
	if cidRemasterSuffix(contentID) != cidRemasterSuffix(queryID) {
		return false
	}
	if remasterid.IsRawCIDShape(queryID) {
		return remasterid.RawCIDEqual(contentID, queryID)
	}
	return true
}

func cidMatchesRemasterFuzzyQuery(contentID, queryID, marker, series string) bool {
	if _, unresolved := remasterid.UnprovenT28CIDNumber(contentID); unresolved && !remasterid.IsRawCIDShape(queryID) {
		return false
	}
	if !cidMatchesRemasterQuery(contentID, queryID, marker, series) {
		return false
	}
	if marker == "ai" {
		return remasterid.IsRawCIDShape(queryID)
	}
	qTail, qOK := remasterid.ParseTail(queryID)
	cTail, cOK := remasterid.ParseTail(contentID)
	if !qOK || !cOK {
		return false
	}
	return qTail.TrimmedNumber() == cTail.TrimmedNumber()
}

func cidRemasterSuffix(id string) string {
	tail, ok := remasterid.ParseTail(id)
	if !ok {
		return ""
	}
	return tail.Suffix
}

func responseContentIDMatchesVariation(body []byte, variation string) bool {
	var data contentIDLookupResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(data.ContentID), strings.TrimSpace(variation))
}

func markerVariationAccept(body []byte, queryID, foldedMarker, series string) bool {
	var data contentIDLookupResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return false
	}
	if !cidMatchesRemasterEvidence(data.ContentID, queryID, foldedMarker, series, data.DVDID) {
		return false
	}
	if remasterid.IsRawCIDShape(queryID) {
		return true
	}
	if data.DVDID != "" {
		return remasterid.DisplayIDsMatch(data.DVDID, queryID)
	}
	return cidMatchesRemasterFuzzyQuery(data.ContentID, queryID, foldedMarker, series)
}

func guardRemasterResult(id string, res *models.ScraperResult) (*models.ScraperResult, error) {
	return guardRemasterResultWithIdentity(id, res, remasterid.IsRawCIDShape(id))
}

func guardRemasterResultWithIdentity(id string, res *models.ScraperResult, rawContentID bool) (*models.ScraperResult, error) {
	foldedMarker, series := classifyRemaster(id)
	if foldedMarker == "" || res == nil {
		return res, nil
	}
	if !cidMatchesRemasterEvidence(res.ContentID, id, foldedMarker, series, res.ID) ||
		(rawContentID && !remasterid.RawCIDEqual(res.ContentID, id)) {
		return nil, models.NewScraperNotFoundError("R18.dev", "response does not carry the requested remaster identity")
	}
	if !rawContentID {
		if res.ID != "" && !remasterid.DisplayIDsMatch(res.ID, id) {
			return nil, models.NewScraperNotFoundError("R18.dev", "response display ID does not match the requested remaster identity")
		}
		res.ID = remasterid.CanonicalDisplayID(res.ID)
	} else if res.ID != "" && remasterid.RawDisplayMatchesCID(res.ContentID, res.ID) {
		res.ID = remasterid.CanonicalDisplayID(res.ID)
	} else {
		res.ID = ""
	}
	return res, nil
}
