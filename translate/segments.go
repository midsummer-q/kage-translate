package translate

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var (
	protectedTextPattern = regexp.MustCompile(`https?://[^\s<>"']+|--[A-Za-z0-9][A-Za-z0-9-]*|\[\[[^\[\]]+\]\]`)
	anyMarkerPattern     = regexp.MustCompile(`\[\[[^\[\]]+\]\]`)
)

// Segment is one block of protected prose sent to a translation provider.
type Segment struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// SegmentDocument binds provider-safe segment markers back to DOM text nodes.
type SegmentDocument struct {
	doc      *html.Node
	bindings []segmentBinding
}

type segmentBinding struct {
	id       string
	expected []string
	texts    []textBinding
}

type textBinding struct {
	node      *html.Node
	open      string
	close     string
	protected map[string]string
}

type segmentBuilder struct {
	text        strings.Builder
	expected    []string
	texts       []textBinding
	nextText    int
	nextProtect int
}

// ExtractSegments creates stable block segments without exposing writable HTML.
func ExtractSegments(doc *html.Node, roots []*html.Node) (*SegmentDocument, []Segment, error) {
	if doc == nil {
		return nil, nil, fmt.Errorf("translation document is required")
	}
	if len(roots) == 0 {
		return nil, nil, fmt.Errorf("translation content roots are required")
	}
	for _, root := range roots {
		if root == nil || !belongsToDocument(root, doc) {
			return nil, nil, fmt.Errorf("translation content root is invalid")
		}
	}

	result := &SegmentDocument{doc: doc}
	segments := make([]Segment, 0, 32)
	seen := make(map[*html.Node]bool)
	appendBlock := func(block *html.Node) {
		if block == nil || seen[block] {
			return
		}
		seen[block] = true
		builder := &segmentBuilder{}
		builder.walk(block, block, false)
		if len(builder.texts) == 0 {
			return
		}
		id := fmt.Sprintf("seg-%06d", len(segments)+1)
		result.bindings = append(result.bindings, segmentBinding{
			id:       id,
			expected: append([]string(nil), builder.expected...),
			texts:    append([]textBinding(nil), builder.texts...),
		})
		segments = append(segments, Segment{ID: id, Text: builder.text.String()})
	}

	appendBlock(firstElement(doc, "title"))
	var visitBlocks func(*html.Node)
	visitBlocks = func(node *html.Node) {
		if node.Type == html.ElementNode && isSegmentBlock(node.Data) {
			appendBlock(node)
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visitBlocks(child)
		}
	}
	for _, root := range roots {
		visitBlocks(root)
	}
	return result, segments, nil
}

func belongsToDocument(node, doc *html.Node) bool {
	for cursor := node; cursor != nil; cursor = cursor.Parent {
		if cursor == doc {
			return true
		}
	}
	return false
}

func firstElement(root *html.Node, name string) *html.Node {
	if root.Type == html.ElementNode && root.Data == name {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if found := firstElement(child, name); found != nil {
			return found
		}
	}
	return nil
}

func isSegmentBlock(name string) bool {
	switch name {
	case "title", "h1", "h2", "h3", "h4", "h5", "h6", "p", "li", "dt", "dd", "caption", "th", "td",
		"a", "button", "label", "legend", "summary", "figcaption", "option", "span":
		return true
	default:
		return false
	}
}

func isExcludedTranslationElement(name string) bool {
	switch name {
	case "script", "style", "code", "pre", "kbd", "samp", "svg", "math":
		return true
	default:
		return false
	}
}

func (builder *segmentBuilder) walk(node, block *html.Node, ancestorHidden bool) {
	hidden := ancestorHidden || nodeHidden(node)
	if hidden {
		return
	}
	if node != block && node.Type == html.ElementNode && isExcludedTranslationElement(node.Data) {
		builder.appendProtected("")
		return
	}
	if node.Type == html.TextNode {
		if strings.TrimSpace(node.Data) != "" {
			builder.appendText(node)
		}
		return
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		builder.walk(child, block, hidden)
	}
}

func (builder *segmentBuilder) appendText(node *html.Node) {
	index := builder.nextText
	builder.nextText++
	open := fmt.Sprintf("[[KAGE_T%d]]", index)
	close := fmt.Sprintf("[[/KAGE_T%d]]", index)
	protected := make(map[string]string)
	content := builder.protectText(node.Data, protected)
	builder.text.WriteString(open)
	builder.expected = append(builder.expected, open)
	builder.appendContentWithTokens(content)
	builder.text.WriteString(close)
	builder.expected = append(builder.expected, close)
	builder.texts = append(builder.texts, textBinding{
		node:      node,
		open:      open,
		close:     close,
		protected: protected,
	})
}

func (builder *segmentBuilder) protectText(source string, protected map[string]string) string {
	matches := protectedTextPattern.FindAllStringIndex(source, -1)
	if len(matches) == 0 {
		return source
	}
	var result strings.Builder
	previous := 0
	for _, match := range matches {
		start, end := match[0], match[1]
		matched := source[start:end]
		if strings.HasPrefix(strings.ToLower(matched), "http") {
			trimmed := strings.TrimRight(matched, ".,;:!?)]}")
			end = start + len(trimmed)
			matched = trimmed
			if matched == "" {
				continue
			}
		}
		result.WriteString(source[previous:start])
		marker := builder.newProtectedMarker()
		result.WriteString(marker)
		protected[marker] = matched
		previous = end
	}
	result.WriteString(source[previous:])
	return result.String()
}

func (builder *segmentBuilder) appendContentWithTokens(content string) {
	previous := 0
	for _, match := range anyMarkerPattern.FindAllStringIndex(content, -1) {
		builder.text.WriteString(content[previous:match[0]])
		token := content[match[0]:match[1]]
		builder.text.WriteString(token)
		builder.expected = append(builder.expected, token)
		previous = match[1]
	}
	builder.text.WriteString(content[previous:])
}

func (builder *segmentBuilder) appendProtected(_ string) {
	marker := builder.newProtectedMarker()
	builder.text.WriteString(marker)
	builder.expected = append(builder.expected, marker)
}

func (builder *segmentBuilder) newProtectedMarker() string {
	marker := fmt.Sprintf("[[KAGE_P%d]]", builder.nextProtect)
	builder.nextProtect++
	return marker
}

// Apply validates every result before changing any bound text node.
func (document *SegmentDocument) Apply(translations map[string]string) error {
	if document == nil || document.doc == nil {
		return fmt.Errorf("translation document is unavailable")
	}
	if len(translations) != len(document.bindings) {
		return fmt.Errorf("translation response did not match requested segments")
	}
	updates := make([]nodeUpdate, 0, len(document.bindings)*2)
	known := make(map[string]bool, len(document.bindings))
	for _, binding := range document.bindings {
		known[binding.id] = true
		translated, ok := translations[binding.id]
		if !ok {
			return fmt.Errorf("translation response missed a segment")
		}
		values, err := validateTranslatedSegment(binding, translated)
		if err != nil {
			return err
		}
		for index, value := range values {
			updates = append(updates, nodeUpdate{node: binding.texts[index].node, text: value})
		}
	}
	for id := range translations {
		if !known[id] {
			return fmt.Errorf("translation response contained an unknown segment")
		}
	}
	for _, update := range updates {
		update.node.Data = update.text
	}
	return nil
}

type nodeUpdate struct {
	node *html.Node
	text string
}

func validateTranslatedSegment(binding segmentBinding, translated string) ([]string, error) {
	matches := anyMarkerPattern.FindAllStringIndex(translated, -1)
	if len(matches) != len(binding.expected) {
		return nil, fmt.Errorf("translation response changed protected markers")
	}
	for index, match := range matches {
		if translated[match[0]:match[1]] != binding.expected[index] {
			return nil, fmt.Errorf("translation response changed protected markers")
		}
	}

	textIndexByOpen := make(map[string]int, len(binding.texts))
	textIndexByClose := make(map[string]int, len(binding.texts))
	for index, text := range binding.texts {
		textIndexByOpen[text.open] = index
		textIndexByClose[text.close] = index
	}
	values := make([]strings.Builder, len(binding.texts))
	active := -1
	previous := 0
	for _, match := range matches {
		between := translated[previous:match[0]]
		if active < 0 {
			if strings.TrimSpace(between) != "" {
				return nil, fmt.Errorf("translation response placed text outside markers")
			}
		} else {
			values[active].WriteString(between)
		}
		token := translated[match[0]:match[1]]
		if index, ok := textIndexByOpen[token]; ok {
			if active >= 0 {
				return nil, fmt.Errorf("translation response nested text markers")
			}
			active = index
		} else if index, ok := textIndexByClose[token]; ok {
			if active != index {
				return nil, fmt.Errorf("translation response mismatched text markers")
			}
			active = -1
		} else if active >= 0 {
			values[active].WriteString(token)
		}
		previous = match[1]
	}
	if active >= 0 || strings.TrimSpace(translated[previous:]) != "" {
		return nil, fmt.Errorf("translation response placed text outside markers")
	}

	result := make([]string, len(binding.texts))
	for index, value := range values {
		text := value.String()
		for marker, original := range binding.texts[index].protected {
			if strings.Count(text, marker) != 1 {
				return nil, fmt.Errorf("translation response changed protected text")
			}
			text = strings.Replace(text, marker, original, 1)
		}
		result[index] = text
	}
	return result, nil
}

// Render serializes the current document as UTF-8 HTML.
func (document *SegmentDocument) Render() ([]byte, error) {
	if document == nil || document.doc == nil {
		return nil, fmt.Errorf("translation document is unavailable")
	}
	var output bytes.Buffer
	if err := html.Render(&output, document.doc); err != nil {
		return nil, fmt.Errorf("translation document could not be rendered")
	}
	return output.Bytes(), nil
}

type textNodeSegment struct {
	request Segment
	open    string
	close   string
}

func splitSegmentTextNodes(segment Segment) []textNodeSegment {
	matches := anyMarkerPattern.FindAllStringIndex(segment.Text, -1)
	parts := make([]textNodeSegment, 0, len(matches)/2)
	start := -1
	contentStart := -1
	cursor := 0
	expectedClose := ""
	for _, match := range matches {
		token := segment.Text[match[0]:match[1]]
		if strings.HasPrefix(token, "[[KAGE_T") {
			if start >= 0 {
				return nil
			}
			index := strings.TrimSuffix(strings.TrimPrefix(token, "[[KAGE_T"), "]]")
			if index == "" {
				return nil
			}
			start = match[0]
			contentStart = match[1]
			expectedClose = "[[/KAGE_T" + index + "]]"
			continue
		}
		if start >= 0 && token == expectedClose {
			parts = append(parts, textNodeSegment{
				request: Segment{ID: segment.ID, Text: segment.Text[contentStart:match[0]]},
				open:    segment.Text[cursor:contentStart],
				close:   token,
			})
			cursor = match[1]
			start = -1
			contentStart = -1
			expectedClose = ""
		}
	}
	if start >= 0 || len(parts) < 2 {
		return nil
	}
	parts[len(parts)-1].close += segment.Text[cursor:]
	var joined strings.Builder
	for _, part := range parts {
		joined.WriteString(part.open)
		joined.WriteString(part.request.Text)
		joined.WriteString(part.close)
	}
	if joined.String() != segment.Text {
		return nil
	}
	return parts
}
