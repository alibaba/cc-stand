package gmailtest

import (
	"embed"
	"strings"
)

// Mails written for tests, as real programs would send them: a newsletter, replies
// from Outlook, Apple Mail and QQ, an invitation, an invoice, broken and hostile
// ones. Names, addresses and numbers are made up.
//
//go:embed mails
var mails embed.FS

// Saved returns one of them by its name, such as "newsletter".
func Saved(name string) string {
	b, err := mails.ReadFile("mails/" + name + ".eml")
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Picture returns "logo" or "photo", the pictures the saved mails bring along.
func Picture(name string) []byte {
	b, err := mails.ReadFile("mails/" + name + ".png")
	if err != nil {
		panic(err)
	}
	return b
}

func SavedNames() (out []string) {
	list, _ := mails.ReadDir("mails")
	for _, f := range list {
		if name, ok := strings.CutSuffix(f.Name(), ".eml"); ok {
			out = append(out, name)
		}
	}
	return
}
