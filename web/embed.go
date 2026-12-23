// Package web is the customer's ordering page: plain HTML, CSS and
// JavaScript with no build step, built into the relay binary.
package web

import "embed"

//go:embed index.html app.js style.css
var Page embed.FS
