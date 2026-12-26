package transpiler

import "strings"

type sqlBoolTerm struct {
	op   string
	expr string
}

const maxSingleLineBuilderSQLLen = 100

// asciiToUpper uppercases ASCII a-z only, guaranteeing equal byte length for all UTF-8 strings.
func asciiToUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// splitTopLevelBoolTerms splits a SQL boolean predicate (WHERE / HAVING body) at top-level
// AND / OR operators while keeping quoted strings, parenthesized groups, CASE...END blocks,
// and BETWEEN ... AND ... predicates intact on a single term.
func splitTopLevelBoolTerms(sqlExpr string) []sqlBoolTerm {
	trimmed := strings.TrimSpace(sqlExpr)
	if trimmed == "" {
		return nil
	}
	upper := asciiToUpper(trimmed)
	var terms []sqlBoolTerm
	depth := 0
	caseDepth := 0
	betweenPending := false
	termStart := 0
	pendingOp := ""

	for i := 0; i < len(upper); {
		ch := upper[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(upper, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 {
			if matchKeywordAt(upper, i, "CASE") {
				caseDepth++
				i += len("CASE")
				continue
			}
			if caseDepth > 0 && matchKeywordAt(upper, i, "END") {
				caseDepth--
				i += len("END")
				continue
			}
		}
		if depth == 0 && caseDepth == 0 {
			if matchKeywordAt(upper, i, "BETWEEN") {
				betweenPending = true
				i += len("BETWEEN")
				continue
			}
			if betweenPending && matchKeywordAt(upper, i, "AND") {
				betweenPending = false
				i += len("AND")
				continue
			}
			if op, opLen, matched := matchTopLevelBoolOp(upper, i); matched {
				if part := strings.TrimSpace(trimmed[termStart:i]); part != "" {
					terms = append(terms, sqlBoolTerm{op: pendingOp, expr: part})
				}
				pendingOp = op
				i += opLen
				for i < len(upper) && isSQLSpace(upper[i]) {
					i++
				}
				termStart = i
				continue
			}
		}
		i++
	}

	if tail := strings.TrimSpace(trimmed[termStart:]); tail != "" {
		terms = append(terms, sqlBoolTerm{op: pendingOp, expr: tail})
	}
	return terms
}

func matchTopLevelBoolOp(upper string, idx int) (string, int, bool) {
	if matchKeywordAt(upper, idx, "AND") {
		return "AND", len("AND"), true
	}
	if matchKeywordAt(upper, idx, "OR") {
		return "OR", len("OR"), true
	}
	return "", 0, false
}

func formatMultilineClauseTerms(keyword string, terms []sqlBoolTerm) string {
	if len(terms) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, term := range terms {
		if i == 0 {
			sb.WriteString("\n    ")
			sb.WriteString(keyword)
			sb.WriteString(" ")
			sb.WriteString(term.expr)
			continue
		}
		op := term.op
		if op == "" {
			op = "AND"
		}
		sb.WriteString("\n      ")
		sb.WriteString(op)
		sb.WriteString(" ")
		sb.WriteString(term.expr)
	}
	return sb.String()
}

func extractFromLineIndent(query string, idxFrom int) string {
	fromPos := idxFrom
	if fromPos >= 0 && fromPos < len(query) && isSQLSpace(query[fromPos]) {
		fromPos++
	}
	if fromPos <= 0 || fromPos > len(query) {
		return ""
	}
	lineStart := strings.LastIndexByte(query[:fromPos], '\n')
	if lineStart == -1 {
		return ""
	}
	prefix := query[lineStart+1 : fromPos]
	for i := 0; i < len(prefix); i++ {
		if prefix[i] != ' ' && prefix[i] != '\t' {
			return ""
		}
	}
	return prefix
}

// collapseSQLWhitespace collapses whitespace runs outside quoted SQL literals into single spaces.
func collapseSQLWhitespace(sql string) string {
	trimmed := strings.TrimSpace(sql)
	if !strings.ContainsAny(trimmed, "\n\r\t") {
		return trimmed
	}
	var sb strings.Builder
	sb.Grow(len(trimmed))
	inSpace := false
	for i := 0; i < len(trimmed); {
		ch := trimmed[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			end := skipQuotedSpan(trimmed, i)
			sb.WriteString(trimmed[i:end])
			inSpace = false
			i = end
			continue
		}
		if isSQLSpace(ch) {
			if !inSpace {
				sb.WriteByte(' ')
				inSpace = true
			}
			i++
			continue
		}
		sb.WriteByte(ch)
		inSpace = false
		i++
	}
	return strings.TrimSpace(sb.String())
}
