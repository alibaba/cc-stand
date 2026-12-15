package main

import (
	"embed"
	"io/fs"
)

//go:embed webdist
var embeddedWebDist embed.FS

func embeddedWebFS() fs.FS {
	sub, err := fs.Sub(embeddedWebDist, "webdist")
	if err != nil {
		return nil
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil
	}
	return sub
}
