// Package owner holds the sentences that the owner of the app reads.
package owner

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// Said is a sentence that the client shows in the owner's language. The id is
// stable and the values are what changes in it. The English text stays what the
// daemon stores, compares and logs, and what a client shows that does not know
// the id.
//
// A Said is an error too, so that a connector can return what the owner should read.
type Said struct {
	ID, Text string
	Args     map[string]any
	// Detail is what a tool or service said itself, for support. It is never translated.
	Detail string
}

// Name is a value with words of its own, such as an autopilot mode: the client
// gets the key and names it, the English sentence gets the English.
type Name struct{ Key, English string }

// Say fills the {name} places of the English with the values that follow it:
// strings, whole numbers, Names or, for a sentence within this one, another Said.
func Say(id, english string, values ...any) Said {
	s := Said{ID: id, Args: map[string]any{}}
	places := make([]string, 0, len(values))
	for i := 0; i+1 < len(values); i += 2 {
		name, value := values[i].(string), values[i+1]
		text := ""
		switch v := value.(type) {
		case Name:
			value, text = v.Key, v.English
		case Said:
			value, text = v.Record(), v.Text
		case string:
			text = v
		case int:
			text = strconv.Itoa(v)
		case int64:
			text = strconv.FormatInt(v, 10)
		default:
			panic("owner.Say takes strings, whole numbers, Names and Saids")
		}
		s.Args[name] = value
		places = append(places, "{"+name+"}", text)
	}
	s.Text = strings.NewReplacer(places...).Replace(english)
	return s
}

var credential = regexp.MustCompile(`(?i)\b(?:xox[a-z][.-]|xapp-|ya29\.|1//|GOCSPX-|sk-|eyJ|bearer\s+)[\w./~+=-]{6,}`)

// With adds what a tool or service said itself, in one line and without anything
// that looks like a credential.
func (s Said) With(detail string) Said {
	line := []rune(credential.ReplaceAllString(strings.Join(strings.Fields(detail), " "), "[redacted]"))
	s.Detail = string(line[:min(len(line), 300)])
	return s
}

func (s Said) Error() string { return s.Text }

func (s Said) Record() map[string]any {
	r := map[string]any{"id": s.ID, "args": s.Args, "text": s.Text}
	if s.Detail != "" {
		r["detail"] = s.Detail
	}
	return r
}

// Put writes the sentence into a field, and beside it how to say it. The client
// compares the two texts, so a later plain sentence in the field is never lost.
// A sentence without an id, such as a service's own words, is written alone.
func (s Said) Put(r map[string]any, field string) {
	r[field] = s.Text
	if delete(r, field+"Said"); s.ID != "" {
		r[field+"Said"] = s.Record()
	}
}

func (s Said) MarshalJSON() ([]byte, error) { return json.Marshal(s.Record()) }

// Plain is a sentence that only exists as it is: a service's or a tool's own words.
func Plain(text string) Said { return Said{Text: text} }

// Find returns the sentence for the owner that an error carries.
func Find(err error) (Said, bool) {
	var s Said
	ok := errors.As(err, &s)
	return s, ok
}
