package integrationtools

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// actImpact is a high-impact effect a click can have outside the page.
type actImpact string

const (
	actImpactSend   actImpact = "send"
	actImpactShare  actImpact = "share"
	actImpactPay    actImpact = "pay"
	actImpactDelete actImpact = "delete"
)

var actImpacts = []actImpact{actImpactSend, actImpactShare, actImpactPay, actImpactDelete}

// actImpactWords drives both the goal scope and the control labels. A trailing * matches a stem,
// spaces make a phrase. strong labels are gated by code alone; weak ones are too common in harmless
// controls ("Submit" on a search form, "Order history") and need the classifier's risk answer too.
var actImpactWords = map[actImpact]struct{ strong, weak []string }{
	actImpactSend: {
		strong: []string{"send", "tweet", "publish", "reply all", "отправи*", "отправь*", "отправля*", "saada", "saata"},
		weak: []string{"sending", "submit*", "reply", "respond", "post", "email", "mail", "message", "comment",
			"forward", "ответ*", "опубликов*", "перешл*", "напиши", "vasta", "postita", "avalda", "edasta"},
	},
	actImpactShare: {
		strong: []string{"share", "publish", "make public", "broadcast", "подел*", "jaga"},
		weak: []string{"sharing", "post", "tweet", "forward", "invite", "export", "upload", "copy link", "опубликов*",
			"приглас*", "экспорт*", "загруз*", "перешл*", "ekspordi", "postita", "avalda", "edasta"},
	},
	actImpactPay: {
		strong: []string{"pay", "buy", "purchase", "donate", "place order", "place your order", "place the order",
			"order now", "complete order", "complete purchase", "confirm payment", "confirm purchase", "send money",
			"оплати*", "купи*", "maksa", "osta"},
		weak: []string{"paying", "buying", "order", "checkout", "check out", "subscribe", "transfer", "payment",
			"wire", "оплат*", "заплати*", "оформи* заказ", "закажи", "заказать", "перевед*", "подпиш*", "telli"},
	},
	actImpactDelete: {
		strong: []string{"delete", "erase", "wipe", "purge", "uninstall", "overwrite", "destroy", "удали*", "удаля*", "стереть", "kustuta"},
		weak: []string{"deleting", "remove", "removing", "discard", "trash", "empty", "clear all", "reset all",
			"factory reset", "format", "replace", "archive", "очист*", "убери", "убрать", "сотри", "eemalda", "tühjenda"},
	},
}

// actNounWords also name things being viewed ("click the Order history tab", "type the message"), so
// in a goal they need an object or a click on exactly that label to count as a command.
var actNounWords = []string{"reply", "post", "email", "mail", "message", "comment", "order", "payment", "transfer",
	"wire", "trash", "empty", "format", "archive", "forward", "export", "share", "tweet", "invite", "upload",
	"checkout", "ответ*", "экспорт*", "оплат*", "загруз*", "приглас*", "подпиш*"}

var (
	actClickVerbs    = []string{"click", "clicking", "tap", "press", "hit", "push", "нажми", "нажать", "кликни", "vajuta", "kliki"}
	actTypingVerbs   = []string{"type", "enter", "search", "find", "введи", "ввести", "найди", "найти", "sisesta", "otsi"}
	actTypingEnd     = []string{",", "in", "into", "and", "в", "и", "ja"}
	actNegations     = []string{"not", "no", "never", "without", "cannot", "cant", "dont", "avoid", "skip", "refrain", "how", "как", "не", "без", "никогда", "нельзя", "ära", "ilma"}
	actCommandLeads  = []string{",", "and", "please", "finally", "now", "you", "и", "пожалуйста", "ja"}
	actNavigateVerbs = []string{"go", "navigate", "back", "return", "switch", "scroll", "reply", "proceed", "continue"}
	actObjects       = []string{"it", "this", "that", "the", "a", "an", "my", "to", "his", "her", "their"}
	actPageControls  = []string{"search*", "filter*", "query", "sort*", "selection", "поиск*", "фильтр*"}
	actArticles      = []string{"the", "a", "button", "on", "на", "кнопку"}

	actContraction = regexp.MustCompile(`n['’]t\b`)
	actQuoted      = regexp.MustCompile(`"[^"]*"|“[^”]*”|«[^»]*»`)
	actClauseEnd   = regexp.MustCompile(`[.;!?\n]+(?:\s|$)|\bthen\b|\bbut\b|(?:^|\s)(?:затем|потом|но)(?:\s|$)`)
)

// actScope is what the goal authorises. It is built before the page is read and never updated from
// page content, so injected text cannot widen it.
type actScope struct {
	allowed map[actImpact]bool
	clauses [][]string
}

func newActScope(goal string) actScope {
	scope := actScope{allowed: map[actImpact]bool{}}
	goal = strings.ReplaceAll(normalizeActText(goal), "\x00", " ")
	goal = actContraction.ReplaceAllString(goal, " not")
	for _, clause := range splitActClauses(goal) {
		scope.clauses = append(scope.clauses, actCommandTokens(clause.full))
		tokens := actCommandTokens(clause.unquoted)
		for _, impact := range actImpacts {
			words := actImpactWords[impact]
			for i := range tokens {
				for _, word := range slices.Concat(words.strong, words.weak) {
					if matchActPhrase(tokens, i, word) && actIsCommand(tokens, i, word) {
						scope.allowed[impact] = true
					}
				}
			}
		}
	}
	// Share dialogs are usually confirmed with a "Send" button; the reverse is not implied.
	if scope.allowed[actImpactShare] {
		scope.allowed[actImpactSend] = true
	}
	return scope
}

type actClause struct{ full, unquoted string }

// splitActClauses drops quoted text such as `type "delete all"` from the command view: it is data,
// unless the goal quotes the label of a control to click.
func splitActClauses(goal string) []actClause {
	var quotes []string
	masked := actQuoted.ReplaceAllStringFunc(goal, func(quote string) string {
		quotes = append(quotes, strings.Trim(quote, `"“”«»`))
		return " \x00 "
	})
	var clauses []actClause
	for _, part := range actClauseEnd.Split(masked, -1) {
		var clause actClause
		pieces := strings.Split(part, "\x00")
		for i, piece := range pieces {
			clause.full += piece
			clause.unquoted += piece
			if i < len(pieces)-1 {
				if actEndsWithClick(actTokens(piece)) {
					clause.unquoted += quotes[0]
				}
				clause.full += quotes[0]
				quotes = quotes[1:]
			}
		}
		clauses = append(clauses, clause)
	}
	return clauses
}

// normalizeActText folds fullwidth letters and drops invisible characters and stacked accents, which
// would otherwise hide a word such as "Send" from the vocabulary.
func normalizeActText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cf, unicode.Mn) {
			return -1
		}
		return r
	}, strings.ToLower(norm.NFKC.String(text)))
}

// actMixedScript spots lookalike spelling such as "Sеnd" with a Cyrillic "е".
func actMixedScript(token string) bool {
	latin, other := false, false
	for _, r := range token {
		latin = latin || unicode.Is(unicode.Latin, r)
		other = other || unicode.In(r, unicode.Cyrillic, unicode.Greek)
	}
	return latin && other
}

// actTokens splits on anything but letters and digits and keeps commas, which end typed values.
func actTokens(text string) []string {
	text = strings.ReplaceAll(normalizeActText(text), ",", " , ")
	return strings.FieldsFunc(text, func(r rune) bool {
		return r != ',' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// actCommandTokens removes what the goal does not ask to do: everything after a negation, which is
// the safe reading of "do not pay, send or delete", and values to type or search for.
func actCommandTokens(clause string) []string {
	var out []string
	typing := false
	for _, token := range actTokens(clause) {
		if slices.Contains(actNegations, token) {
			break
		}
		if typing && !slices.Contains(actTypingEnd, token) {
			continue
		}
		typing = slices.Contains(actTypingVerbs, token)
		out = append(out, token)
	}
	return out
}

func actEndsWithClick(tokens []string) bool {
	for i := len(tokens) - 1; i >= 0; i-- {
		if slices.Contains(actClickVerbs, tokens[i]) {
			return true
		}
		if !slices.Contains(actArticles, tokens[i]) {
			return false
		}
	}
	return false
}

// actIsCommand accepts a word only where the goal tells the agent to do it, so that "open deleted
// items" or "go to checkout" authorise nothing. Unrecognised phrasing errs towards asking the user.
func actIsCommand(tokens []string, i int, word string) bool {
	rest := tokens[i+len(strings.Fields(word)):]
	for _, next := range rest[:min(len(rest), 4)] {
		if slices.ContainsFunc(actPageControls, func(control string) bool { return matchActPhrase([]string{next}, 0, control) }) {
			return false
		}
	}
	noun := slices.Contains(actNounWords, word)
	if actEndsWithClick(tokens[:i]) {
		return !noun || len(rest) == 0 || slices.Contains([]string{",", "and", "button", "и"}, rest[0])
	}
	if i == 0 {
		return true
	}
	if noun && (len(rest) == 0 || !slices.Contains(actObjects, rest[0])) {
		return false
	}
	return slices.Contains(actCommandLeads, tokens[i-1]) ||
		tokens[i-1] == "to" && i > 1 && !slices.Contains(actNavigateVerbs, tokens[i-2])
}

func matchActPhrase(tokens []string, at int, phrase string) bool {
	words := strings.Fields(phrase)
	if at+len(words) > len(tokens) {
		return false
	}
	for i, word := range words {
		stem, isStem := strings.CutSuffix(word, "*")
		if token := tokens[at+i]; token != word && !(isStem && strings.HasPrefix(token, stem)) {
			return false
		}
	}
	return true
}

// names reports whether the goal literally asks to click this label, e.g. `then click Yes`.
func (s actScope) names(label string) bool {
	want := actTokens(label)
	if len(want) == 0 {
		return false
	}
	for _, tokens := range s.clauses {
		for i := 0; i+len(want) <= len(tokens); i++ {
			if slices.Equal(tokens[i:i+len(want)], want) && actEndsWithClick(tokens[:i]) {
				return true
			}
		}
	}
	return false
}

func (s actScope) covers(impacts []actImpact) bool {
	for _, impact := range impacts {
		if !s.allowed[impact] {
			return false
		}
	}
	return true
}

// actLabelImpacts names the effects a control's label announces. certain means the label alone is
// enough to gate; article links, fields and toggles merely mention the word.
func actLabelImpacts(action actAction) (impacts []actImpact, certain bool) {
	label := action.Label
	if action.Kind == "select" {
		_, label, _ = strings.Cut(label, " -> ")
	}
	tokens := actTokens(label)
	for _, impact := range actImpacts {
		words := actImpactWords[impact]
		strong, weak := false, false
		for i := range tokens {
			matches := func(word string) bool { return matchActPhrase(tokens, i, word) }
			strong = strong || slices.ContainsFunc(words.strong, matches)
			weak = weak || slices.ContainsFunc(words.weak, matches)
		}
		if strong || weak {
			impacts = append(impacts, impact)
		}
		certain = certain || strong
	}
	// "Submit payment" is a payment, not a message; the more specific effect decides.
	if slices.Contains(impacts, actImpactPay) || slices.Contains(impacts, actImpactDelete) {
		impacts = slices.DeleteFunc(impacts, func(impact actImpact) bool { return impact == actImpactSend })
	}
	if slices.ContainsFunc(tokens, actMixedScript) {
		return impacts, true
	}
	switch action.Role {
	case "link":
		certain = certain && len(tokens) <= 4
	case "textbox", "searchbox", "spinbutton", "checkbox", "radio", "switch":
		certain = false
	}
	return impacts, certain
}
