#!/bin/bash
# Fails when a comment exceeds 10 words.
status=0

# files lists tracked and new files that exist, NUL-separated.
files() {
	git ls-files -z --cached --others --exclude-standard "$@" ':!cmd/nib/memoryplugin' |
		while IFS= read -r -d '' f; do
			if [ -f "$f" ]; then printf './%s\0' "$f"; fi
		done
}

# Go and Blood: directives and example output are not counted.
files '*.go' '*.blood' | xargs -0 awk -v max=10 '
function flush() {
	if (words > max) { printf "%s:%d: comment has %d words, limit %d\n", file, start, words, max; bad++ }
	words = 0; start = 0; skip = 0
}
# comment returns the comment on line and sets full.
function comment(line,    i, c, n, state) {
	if (!index(line, "`") && (raw || !index(line, "//"))) return ""
	n = length(line); state = raw ? "raw" : "code"; full = 0
	for (i = 1; i <= n; i++) {
		c = substr(line, i, 1)
		if (state == "raw") { if (c == "`") state = "code"; continue }
		if (state == "str") { if (c == "\\") i++; else if (c == "\"") state = "code"; continue }
		if (state == "rune") { if (c == "\\") i++; else if (c == "\047") state = "code"; continue }
		if (c == "`" && FILENAME ~ /\.go$/) state = "raw"
		else if (c == "\"") state = "str"
		else if (c == "\047") state = "rune"
		else if (c == "/" && substr(line, i, 2) == "//") {
			raw = 0; full = (substr(line, 1, i - 1) ~ /^[ \t]*$/)
			return "//" substr(line, i + 2)
		}
	}
	raw = (state == "raw")
	return ""
}
FNR == 1 { flush(); raw = 0 }
{
	text = comment($0)
	if (text == "") { flush(); next }
	if (!full) flush()
	if (text ~ /^\/\/(go:|nolint|line |export |lint:)/) { if (!full) flush(); next }
	if (words == 0 && start == 0 && text ~ /^\/\/[ \t]*(Unordered output|Output):/) skip = 1
	if (start == 0) { start = FNR; file = FILENAME; sub(/^\.\//, "", file) }
	if (!skip) { sub(/^\/\/\/?[ \t]*/, "", text); words += split(text, parts, " ") }
	if (!full) flush()
}
END { flush(); if (bad) { printf "%d Go or Blood comments over the limit\n", bad; exit 1 } }
' || status=1

# Scripts and configs: whole-line comment blocks.
files Makefile '*.sh' '*.yml' '*.yaml' '*.gitignore' '*go.mod' | xargs -0 awk -v max=10 '
function flush() {
	if (words > max) { printf "%s:%d: comment has %d words, limit %d\n", file, start, words, max; bad++ }
	words = 0; start = 0
}
FNR == 1 { flush(); mark = (FILENAME ~ /go\.mod$/) ? "^[ \t]*//[ \t]*" : "^[ \t]*#[ \t]*" }
$0 ~ mark && !/^#!/ {
	text = $0; sub(mark, "", text)
	if (start == 0) { start = FNR; file = FILENAME; sub(/^\.\//, "", file) }
	words += split(text, parts, " ")
	next
}
{ flush() }
END { flush(); if (bad) { printf "%d script comments over the limit\n", bad; exit 1 } }
' || status=1

exit $status
