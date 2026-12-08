package main

import (
	"fmt"
	"strings"
)

// tableCells counts the cells of a Markdown table row. A pipe splits cells
// even inside a code span, as in GitHub-flavoured Markdown; only a
// backslash-escaped pipe stays inside its cell.
func tableCells(line string) int {
	row := strings.TrimSpace(line)
	row = strings.TrimPrefix(row, "|")
	if strings.HasSuffix(row, "|") && !strings.HasSuffix(row, "\\|") {
		row = row[:len(row)-1]
	}
	cells := 1
	for i := 0; i < len(row); i++ {
		switch row[i] {
		case '\\':
			i++
		case '|':
			cells++
		}
	}
	return cells
}

// codeFence is the run of backticks or tildes (at least three) that opens or
// closes a fenced code block on this line, or "".
func codeFence(line string) string {
	for _, mark := range []string{"`", "~"} {
		n := len(line) - len(strings.TrimLeft(line, mark))
		if n >= 3 {
			return line[:n]
		}
	}
	return ""
}

// tableProblems names every table row of page whose cell count differs from
// its table's header row: an unescaped pipe in a cell splits it, and the
// rest of the row lands under the wrong column. A table is a run of lines
// starting with "|"; fenced code blocks hold none. A block closes only on a
// run of its own mark at least as long as the one that opened it.
func tableProblems(name, page string) []string {
	var problems []string
	opener := "" // the fence of the open code block, "" outside one
	header := 0
	for i, line := range strings.Split(page, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence := codeFence(trimmed); fence != "" && (opener == "" || strings.HasPrefix(fence, opener) && strings.TrimLeft(trimmed, opener[:1]) == "") {
			if opener == "" {
				opener = fence
			} else {
				opener = ""
			}
			header = 0
			continue
		}
		if opener != "" || !strings.HasPrefix(trimmed, "|") {
			header = 0
			continue
		}
		n := tableCells(trimmed)
		if header == 0 {
			header = n
			continue
		}
		if n != header {
			problems = append(problems, fmt.Sprintf("%s:%d: table row has %d cells, its header has %d (escape a pipe inside a cell as \\|)", name, i+1, n, header))
		}
	}
	return problems
}
