package cal

import (
	"slices"
	"strings"
)

// Marker starts Calen's image block inside DESCRIPTION. Images are plain URLs
// below it, so every other client still shows clickable links:
//
//	Bring the printed invoice.
//
//	📷 Images (calen)
//	https://img.felixadr.com/i/abc.jpg
const Marker = "📷 Images (calen)"

func isHTTP(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// SplitNotes separates a description into the user's notes and image URLs.
func SplitNotes(description string) (string, []string) {
	var notes, images []string
	inBlock := false
	for _, line := range strings.Split(description, "\n") {
		line = strings.TrimSuffix(line, "\r")
		t := strings.TrimSpace(line)
		if t == Marker {
			inBlock = true
			continue
		}
		if inBlock {
			if isHTTP(t) {
				images = append(images, t)
				continue
			}
			if t == "" {
				continue
			}
			inBlock = false
		}
		notes = append(notes, line)
	}
	return strings.TrimRight(strings.Join(notes, "\n"), " \t\r\n"), images
}

// JoinNotes is the inverse of SplitNotes.
func JoinNotes(notes string, images []string) string {
	notes = strings.TrimRight(notes, " \t\r\n")
	if len(images) == 0 {
		return notes
	}
	if notes != "" {
		notes += "\n\n"
	}
	return notes + Marker + "\n" + strings.Join(images, "\n")
}

// setNotes writes the description block and the matching ATTACH links.
func (e *Event) setNotes(notes string, images []string) {
	_, old := SplitNotes(e.Description)
	e.Description = JoinNotes(notes, images)
	if slices.Equal(old, images) {
		return
	}
	e.Attachments = slices.DeleteFunc(slices.Clone(e.Attachments), func(a string) bool {
		return slices.Contains(old, a) || slices.Contains(images, a)
	})
	e.Attachments = append(e.Attachments, images...)
}

// DisplayLocation shows a place name instead of a raw maps URL.
func (e *Event) DisplayLocation() string {
	loc := strings.TrimSpace(e.Location)
	if isHTTP(loc) {
		if m := FindMaps(loc); m != nil {
			if m.Place != "" {
				return m.Place
			}
			return "Map location"
		}
		if FindMeeting(loc) != nil {
			return "Online"
		}
	}
	return loc
}
