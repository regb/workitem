package view

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/regb/workitem/internal/model"
)

// Search fields, from the strongest match to the weakest.
const (
	SearchFieldTitle       = "title"
	SearchFieldLabels      = "labels"
	SearchFieldDescription = "description"
	SearchFieldNotes       = "notes"
)

var searchFields = []string{SearchFieldTitle, SearchFieldLabels, SearchFieldDescription, SearchFieldNotes}

// DefaultSearchLimit is how many results a search returns unless asked.
const DefaultSearchLimit = 50

// excerptRunes is about how much text an excerpt shows around a match.
const excerptRunes = 140

// SearchText is an item's searchable text kept outside its manifest: the
// description and the notes log, attachment names included. It keeps them
// folded too, which costs more than searching them.
type SearchText struct {
	description, notes             string
	foldedDescription, foldedNotes string
}

func NewSearchText(description string, notes []string) SearchText {
	joined := strings.Join(notes, "\n")
	return SearchText{description: description, notes: joined, foldedDescription: fold(description), foldedNotes: fold(joined)}
}

// Size is how many bytes of text it holds.
func (t SearchText) Size() int {
	return len(t.description) + len(t.notes) + len(t.foldedDescription) + len(t.foldedNotes)
}

type SearchOptions struct {
	Query string
	// Match limits results to the items it accepts; nil searches all of
	// them. It is asked before any text is read.
	Match func(model.Manifest) bool
	Limit int
}

// SearchHit is a matching item, with the strongest field it matched in and,
// for longer text, an excerpt around the match.
type SearchHit struct {
	Item
	Field   string `json:"field"`
	Excerpt string `json:"excerpt,omitempty"`
}

type SearchResult struct {
	Query string      `json:"query"`
	Items []SearchHit `json:"items"`
	// Total counts every match, also those past the limit.
	Total int `json:"total"`
}

// Search finds items whose title, slug, labels, description or notes
// contain every term of the query, ignoring case. A quoted phrase is one
// term. Results rank by the strongest field any term matched in, then by
// most recent update. text reads an item's description and notes, and is
// asked only for items the title and labels did not already decide.
func Search(manifests []model.Manifest, opts SearchOptions, folders int, text func(model.Manifest) SearchText) SearchResult {
	terms := SearchTerms(opts.Query)
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	result := SearchResult{Query: opts.Query, Items: []SearchHit{}}
	if len(terms) == 0 {
		return result
	}
	type match struct {
		manifest *model.Manifest
		field    int
		text     SearchText
	}
	matches := []match{}
	for i := range manifests {
		m := &manifests[i]
		if opts.Match != nil && !opts.Match(*m) {
			continue
		}
		// In the order of searchFields.
		fields := [...]string{fold(m.Title + " " + m.Slug), fold(strings.Join(m.Labels, " ")), "", ""}
		var extra SearchText
		// Description and notes are read only when the title and labels
		// leave a term unmatched.
		if !allIn(terms, fields[:2]...) {
			extra = text(*m)
			fields[2], fields[3] = extra.foldedDescription, extra.foldedNotes
			if !allIn(terms, fields[:]...) {
				continue
			}
		}
		field := slices.IndexFunc(fields[:], func(value string) bool { return anyIn(terms, value) })
		matches = append(matches, match{manifest: m, field: field, text: extra})
	}
	slices.SortStableFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(a.field, b.field), b.manifest.UpdatedAt.Compare(a.manifest.UpdatedAt), cmp.Compare(a.manifest.ID, b.manifest.ID))
	})
	result.Total = len(matches)
	for _, found := range matches[:min(limit, len(matches))] {
		hit := SearchHit{Item: makeItem(*found.manifest, false, folders), Field: searchFields[found.field]}
		switch hit.Field {
		case SearchFieldDescription:
			hit.Excerpt = excerpt(found.text.description, terms)
		case SearchFieldNotes:
			hit.Excerpt = excerpt(found.text.notes, terms)
		}
		result.Items = append(result.Items, hit)
	}
	return result
}

// SearchTerms splits a query into lowercase terms; a quoted phrase stays
// one term.
func SearchTerms(query string) []string {
	terms := []string{}
	for index, part := range strings.Split(query, `"`) {
		if index%2 == 1 {
			if phrase := strings.Join(strings.Fields(fold(part)), " "); phrase != "" {
				terms = append(terms, phrase)
			}
			continue
		}
		terms = append(terms, strings.Fields(fold(part))...)
	}
	return terms
}

// fold lowercases text and collapses its whitespace, so phrases match
// across line breaks.
func fold(text string) string { return strings.Join(strings.Fields(strings.ToLower(text)), " ") }

func allIn(terms []string, values ...string) bool {
	for _, term := range terms {
		if !anyContains(values, term) {
			return false
		}
	}
	return true
}

func anyIn(terms []string, value string) bool {
	for _, term := range terms {
		if strings.Contains(value, term) {
			return true
		}
	}
	return false
}

func anyContains(values []string, term string) bool {
	for _, value := range values {
		if strings.Contains(value, term) {
			return true
		}
	}
	return false
}

// excerpt shows the text around the first match of any term, on one line,
// with an ellipsis where it is cut.
func excerpt(text string, terms []string) string {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	// Lowercased rune by rune, so indexes stay those of the text.
	lower := make([]rune, len(runes))
	for i, r := range runes {
		lower[i] = unicode.ToLower(r)
	}
	at := -1
	for _, term := range terms {
		if index := runeIndex(lower, []rune(term)); index >= 0 && (at < 0 || index < at) {
			at = index
		}
	}
	if at < 0 {
		at = 0
	}
	start := max(0, at-excerptRunes/3)
	end := min(len(runes), start+excerptRunes)
	// Cut on word boundaries.
	for start > 0 && start < at && !unicode.IsSpace(runes[start-1]) {
		start++
	}
	for end < len(runes) && end > at && !unicode.IsSpace(runes[end]) {
		end--
	}
	shown := strings.TrimSpace(string(runes[start:end]))
	if start > 0 {
		shown = "…" + shown
	}
	if end < len(runes) {
		shown += "…"
	}
	return shown
}

func runeIndex(text, term []rune) int {
	for i := 0; i+len(term) <= len(text); i++ {
		if slices.Equal(text[i:i+len(term)], term) {
			return i
		}
	}
	return -1
}
