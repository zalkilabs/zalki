package main

import "github.com/zalkilabs/zalki/internal/termtext"

const installQuestion = pluginReviewQuestion + " "

// plainText shows owner-facing text safely: anything not printable is quoted.
func plainText(value string) string { return termtext.Plain(value) }

// plainLines keeps real line breaks and makes each line safe on its own.
func plainLines(value string) string { return termtext.Lines(value) }
