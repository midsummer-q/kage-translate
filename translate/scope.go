package translate

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
)

// ErrContentScope tells the caller to request an explicit content root.
var ErrContentScope = errors.New("content root could not be identified; use --selector")

// ValidateSelector accepts the documented small, predictable CSS subset.
func ValidateSelector(selector string) error {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return nil
	}
	i := 0
	expectCompound := true
	for i < len(selector) {
		if !expectCompound {
			return fmt.Errorf("content selector is invalid")
		}
		var ok bool
		i, ok = scanCompound(selector, i)
		if !ok {
			return fmt.Errorf("content selector uses unsupported syntax")
		}
		expectCompound = false
		spaces := 0
		for i < len(selector) && isCSSSpace(selector[i]) {
			i++
			spaces++
		}
		if i == len(selector) {
			break
		}
		if selector[i] == '>' {
			i++
			for i < len(selector) && isCSSSpace(selector[i]) {
				i++
			}
			expectCompound = true
			continue
		}
		if spaces > 0 {
			expectCompound = true
			continue
		}
		return fmt.Errorf("content selector uses unsupported syntax")
	}
	if expectCompound {
		return fmt.Errorf("content selector is incomplete")
	}
	return nil
}

func scanCompound(selector string, start int) (int, bool) {
	i := start
	saw := false
	if i < len(selector) && isIdentStart(selector[i]) {
		i = scanIdentifier(selector, i)
		saw = true
	}
	for i < len(selector) && (selector[i] == '#' || selector[i] == '.') {
		i++
		if i >= len(selector) || !isIdentStart(selector[i]) {
			return start, false
		}
		i = scanIdentifier(selector, i)
		saw = true
	}
	return i, saw
}

func scanIdentifier(value string, start int) int {
	i := start + 1
	for i < len(value) && isIdentContinue(value[i]) {
		i++
	}
	return i
}

func isIdentStart(value byte) bool {
	return value == '_' || value == '-' || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}

func isIdentContinue(value byte) bool {
	return isIdentStart(value) || value >= '0' && value <= '9'
}

func isCSSSpace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\r' || value == '\n' || value == '\f'
}

// ContentRule identifies a stable, semantic way to select page content.
type ContentRule struct {
	Kind  string `json:"kind"`
	Value string `json:"value,omitempty"`
}

// CandidateDecision captures only aggregate evidence for one scope candidate.
type CandidateDecision struct {
	Rule         ContentRule `json:"rule"`
	Accepted     bool        `json:"accepted"`
	Reason       string      `json:"reason"`
	VisibleChars int         `json:"visible_chars"`
	LinkChars    int         `json:"link_chars"`
}

// ScopeDecision explains the conservative selection made for one page.
type ScopeDecision struct {
	RelPath    string              `json:"rel_path,omitempty"`
	Strategy   string              `json:"strategy"`
	Rule       ContentRule         `json:"rule"`
	Candidates []CandidateDecision `json:"candidates,omitempty"`
}

// FindContentRoots preserves the original content-scope API.
func FindContentRoots(doc *html.Node, cfg Config) ([]*html.Node, error) {
	roots, _, err := FindContentRootsDetailed(doc, cfg)
	return roots, err
}

// FindContentRootsDetailed chooses a root and records non-content text only as
// aggregate character counts, never as page text.
func FindContentRootsDetailed(doc *html.Node, cfg Config) ([]*html.Node, ScopeDecision, error) {
	decision := ScopeDecision{}
	if doc == nil {
		return nil, decision, ErrContentScope
	}
	if strings.TrimSpace(cfg.Selector) != "" {
		if err := ValidateSelector(cfg.Selector); err != nil {
			return nil, decision, err
		}
		selector, err := cascadia.Parse(strings.TrimSpace(cfg.Selector))
		if err != nil {
			return nil, decision, fmt.Errorf("content selector is invalid")
		}
		matches := cascadia.QueryAll(doc, selector)
		visible := matches[:0]
		for _, node := range matches {
			if !hiddenBySelfOrAncestor(node) {
				visible = append(visible, node)
			}
		}
		if len(visible) == 0 {
			return nil, ScopeDecision{Strategy: "selector", Rule: ContentRule{Kind: "selector", Value: strings.TrimSpace(cfg.Selector)}}, ErrContentScope
		}
		return visible, ScopeDecision{Strategy: "selector", Rule: ContentRule{Kind: "selector", Value: strings.TrimSpace(cfg.Selector)}}, nil
	}
	if cfg.Scope == ScopeAll {
		if body := firstVisibleElement(doc, func(node *html.Node) bool { return node.Data == "body" }); body != nil {
			return []*html.Node{body}, ScopeDecision{Strategy: "scope_all", Rule: ContentRule{Kind: "body"}}, nil
		}
		return nil, decision, ErrContentScope
	}
	if cfg.Scope != ScopeMain {
		return nil, decision, ErrContentScope
	}
	profileCandidates := make([]CandidateDecision, 0, 2)
	if cfg.ProfileRule != (ContentRule{}) && !ruleSupported(cfg.ProfileRule) {
		profileCandidates = append(profileCandidates, CandidateDecision{Rule: ContentRule{Kind: "invalid-profile-rule"}, Reason: "profile rule is unsupported"})
	} else if ruleSupported(cfg.ProfileRule) {
		matches := visibleElements(doc, rulePredicate(cfg.ProfileRule))
		if len(matches) == 1 {
			visible, links, _, _ := contentStats(matches[0])
			candidate := contentCandidate(cfg.ProfileRule, visible, links, "profile")
			if candidate.Accepted {
				return matches, ScopeDecision{Strategy: "profile", Rule: cfg.ProfileRule, Candidates: []CandidateDecision{candidate}}, nil
			}
			profileCandidates = append(profileCandidates, candidate)
		}
		if len(matches) == 0 {
			profileCandidates = append(profileCandidates, CandidateDecision{Rule: cfg.ProfileRule, Reason: "profile rule has no visible match"})
		} else {
			for _, match := range matches {
				visible, links, _, _ := contentStats(match)
				profileCandidates = append(profileCandidates, CandidateDecision{Rule: cfg.ProfileRule, Reason: "profile rule has multiple visible matches", VisibleChars: visible, LinkChars: links})
			}
		}
	}
	semanticCandidates := make([]CandidateDecision, 0, len(profileCandidates)+3)
	semanticCandidates = append(semanticCandidates, profileCandidates...)
	for _, rule := range []ContentRule{{Kind: "main"}, {Kind: "article"}, {Kind: "role-main"}} {
		matches := visibleElements(doc, rulePredicate(rule))
		if len(matches) == 1 {
			visible, links, _, _ := contentStats(matches[0])
			candidate := contentCandidate(rule, visible, links, "semantic")
			semanticCandidates = append(semanticCandidates, candidate)
			if candidate.Accepted {
				return matches, ScopeDecision{Strategy: "semantic", Rule: rule, Candidates: semanticCandidates}, nil
			}
		}
		if len(matches) > 1 {
			for _, match := range matches {
				visible, links, _, _ := contentStats(match)
				semanticCandidates = append(semanticCandidates, CandidateDecision{Rule: rule, Reason: "ambiguous semantic matches", VisibleChars: visible, LinkChars: links})
			}
		}
	}
	roots, heuristicDecision, err := heuristicContentRootDetailed(doc)
	heuristicDecision.Candidates = append(semanticCandidates, heuristicDecision.Candidates...)
	return roots, heuristicDecision, err
}

// contentCandidate applies the same minimum visible-content and link-ratio
// gate to explicit semantic/profile roots as to heuristic roots.
func contentCandidate(rule ContentRule, visible, links int, source string) CandidateDecision {
	candidate := CandidateDecision{Rule: rule, VisibleChars: visible, LinkChars: links}
	// Semantic and profiled roots already express a high-confidence author
	// intent; require actual visible text, while keeping the stricter 80-rune
	// threshold for unlabelled heuristic candidates.
	if visible == 0 {
		candidate.Reason = "too little visible content"
		return candidate
	}
	if visible-2*links <= 0 {
		candidate.Reason = "link-dominated visible content"
		return candidate
	}
	candidate.Accepted = true
	candidate.Reason = "unique visible " + source + " match"
	return candidate
}

func ruleSupported(rule ContentRule) bool {
	if strings.TrimSpace(rule.Value) != "" {
		return false
	}
	switch rule.Kind {
	case "main", "article", "role-main", "body":
		return true
	default:
		return false
	}
}

func rulePredicate(rule ContentRule) func(*html.Node) bool {
	switch rule.Kind {
	case "main":
		return func(node *html.Node) bool { return node.Data == "main" }
	case "article":
		return func(node *html.Node) bool { return node.Data == "article" }
	case "role-main":
		return func(node *html.Node) bool { return strings.EqualFold(attrValue(node, "role"), "main") }
	case "body":
		return func(node *html.Node) bool { return node.Data == "body" }
	default:
		return func(*html.Node) bool { return false }
	}
}

type scopeScore struct {
	node         *html.Node
	score        int
	visibleChars int
}

func heuristicContentRoot(doc *html.Node) ([]*html.Node, error) {
	roots, _, err := heuristicContentRootDetailed(doc)
	return roots, err
}

func heuristicContentRootDetailed(doc *html.Node) ([]*html.Node, ScopeDecision, error) {
	decision := ScopeDecision{Strategy: "heuristic", Rule: ContentRule{Kind: "heuristic"}}
	candidates := visibleElements(doc, func(node *html.Node) bool {
		return node.Data == "div" || node.Data == "section" || node.Data == "td"
	})
	scores := make([]scopeScore, 0, len(candidates))
	byNode := make(map[*html.Node]int, len(candidates))
	for _, candidate := range candidates {
		visibleChars, linkChars, paragraphs, headings := contentStats(candidate)
		decision.Candidates = append(decision.Candidates, CandidateDecision{Rule: ContentRule{Kind: "heuristic"}, Reason: "too little visible content", VisibleChars: visibleChars, LinkChars: linkChars})
		byNode[candidate] = len(decision.Candidates) - 1
		if visibleChars < 80 {
			continue
		}
		scores = append(scores, scopeScore{
			node:         candidate,
			visibleChars: visibleChars,
			score:        visibleChars - 2*linkChars + 40*paragraphs + 20*headings,
		})
	}
	filtered := removeRedundantAncestors(scores)
	kept := make(map[*html.Node]bool, len(filtered))
	for _, score := range filtered {
		kept[score.node] = true
	}
	for _, score := range scores {
		if !kept[score.node] {
			decision.Candidates[byNode[score.node]].Reason = "redundant ancestor"
		}
	}
	scores = filtered
	if len(scores) == 0 {
		body := firstVisibleElement(doc, func(node *html.Node) bool { return node.Data == "body" })
		if body == nil {
			return nil, decision, ErrContentScope
		}
		visibleChars, linkChars, paragraphs, headings := contentStats(body)
		if visibleChars < 80 || paragraphs < 2 || headings < 1 || visibleChars-2*linkChars <= 0 {
			return nil, decision, ErrContentScope
		}
		return []*html.Node{body}, ScopeDecision{Strategy: "body", Rule: ContentRule{Kind: "body"}, Candidates: decision.Candidates}, nil
	}
	sort.SliceStable(scores, func(i, j int) bool { return scores[i].score > scores[j].score })
	winner := scores[0]
	if winner.score <= 0 {
		for _, score := range scores {
			decision.Candidates[byNode[score.node]].Reason = "non-positive content score"
		}
		return nil, decision, ErrContentScope
	}
	if len(scores) > 1 {
		runnerUp := scores[1]
		if runnerUp.score > 0 && winner.score*100 < runnerUp.score*120 {
			for _, score := range scores {
				decision.Candidates[byNode[score.node]].Reason = "ambiguous heuristic score"
			}
			return nil, decision, ErrContentScope
		}
	}
	decision.Candidates[byNode[winner.node]].Accepted = true
	decision.Candidates[byNode[winner.node]].Reason = "highest conservative content score"
	for _, score := range scores[1:] {
		decision.Candidates[byNode[score.node]].Reason = "lower content score"
	}
	return []*html.Node{winner.node}, decision, nil
}

func removeRedundantAncestors(scores []scopeScore) []scopeScore {
	filtered := make([]scopeScore, 0, len(scores))
	for i, candidate := range scores {
		redundant := false
		for j, other := range scores {
			if i == j || !isDescendant(other.node, candidate.node) {
				continue
			}
			if other.visibleChars*100 >= candidate.visibleChars*80 && other.score*100 >= candidate.score*80 {
				redundant = true
				break
			}
		}
		if !redundant {
			filtered = append(filtered, candidate)
		}
	}
	return filtered
}

func isDescendant(node, ancestor *html.Node) bool {
	for cursor := node.Parent; cursor != nil; cursor = cursor.Parent {
		if cursor == ancestor {
			return true
		}
	}
	return false
}

func visibleElements(root *html.Node, predicate func(*html.Node) bool) []*html.Node {
	result := make([]*html.Node, 0, 8)
	var walk func(*html.Node, bool)
	walk = func(node *html.Node, ancestorHidden bool) {
		hidden := ancestorHidden || nodeHidden(node)
		if !hidden && node.Type == html.ElementNode && predicate(node) {
			result = append(result, node)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, hidden)
		}
	}
	walk(root, false)
	return result
}

func firstVisibleElement(root *html.Node, predicate func(*html.Node) bool) *html.Node {
	matches := visibleElements(root, predicate)
	if len(matches) == 0 {
		return nil
	}
	return matches[0]
}

func hiddenBySelfOrAncestor(node *html.Node) bool {
	for cursor := node; cursor != nil; cursor = cursor.Parent {
		if nodeHidden(cursor) {
			return true
		}
	}
	return false
}

func nodeHidden(node *html.Node) bool {
	if node.Type != html.ElementNode {
		return false
	}
	for _, attribute := range node.Attr {
		switch {
		case strings.EqualFold(attribute.Key, "hidden"):
			return true
		case strings.EqualFold(attribute.Key, "aria-hidden") && strings.EqualFold(strings.TrimSpace(attribute.Val), "true"):
			return true
		case strings.EqualFold(attribute.Key, "style"):
			for _, declaration := range strings.Split(strings.ToLower(attribute.Val), ";") {
				parts := strings.SplitN(declaration, ":", 2)
				if len(parts) != 2 {
					continue
				}
				property := strings.TrimSpace(parts[0])
				value := strings.TrimSpace(parts[1])
				value = strings.TrimSpace(strings.TrimSuffix(value, "!important"))
				if property == "display" && value == "none" || property == "visibility" && value == "hidden" {
					return true
				}
			}
		}
	}
	return false
}

func attrValue(node *html.Node, key string) string {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, key) {
			return attribute.Val
		}
	}
	return ""
}

func contentStats(root *html.Node) (visibleChars, linkChars, paragraphs, headings int) {
	var walk func(*html.Node, bool, bool)
	walk = func(node *html.Node, ancestorHidden, inLink bool) {
		hidden := ancestorHidden || nodeHidden(node)
		if hidden {
			return
		}
		if node.Type == html.ElementNode {
			if isExcludedTranslationElement(node.Data) {
				return
			}
			if node.Data == "a" {
				inLink = true
			}
			if node.Data == "p" {
				paragraphs++
			}
			if len(node.Data) == 2 && node.Data[0] == 'h' && node.Data[1] >= '1' && node.Data[1] <= '6' {
				headings++
			}
		}
		if node.Type == html.TextNode {
			text := strings.Join(strings.Fields(node.Data), " ")
			count := utf8.RuneCountInString(text)
			visibleChars += count
			if inLink {
				linkChars += count
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, hidden, inLink)
		}
	}
	walk(root, false, false)
	return visibleChars, linkChars, paragraphs, headings
}
