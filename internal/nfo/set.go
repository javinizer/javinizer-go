package nfo

import (
	"encoding/xml"
	"strings"
)

// SetString is the movie series/collection name.
type SetString string

// MarshalXML emits the tiered <set><name>...</name></set> structure.
func (s SetString) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	if s == "" {
		return nil
	}
	return e.EncodeElement(struct {
		Name string `xml:"name"`
	}{Name: string(s)}, start)
}

// UnmarshalXML accepts both the tiered <set><name>...</name></set> form and the legacy flat <set>Name</set> form.
func (s *SetString) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var flat strings.Builder
	var name string
	hasName := false
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.CharData:
			flat.Write(t)
		case xml.StartElement:
			if t.Name.Local == "name" {
				var n string
				if err := d.DecodeElement(&n, &t); err != nil {
					return err
				}
				name = strings.TrimSpace(n)
				hasName = true
			} else if err := d.Skip(); err != nil {
				return err
			}
		case xml.EndElement:
			if hasName {
				*s = SetString(name)
			} else {
				*s = SetString(strings.TrimSpace(flat.String()))
			}
			return nil
		}
	}
}
