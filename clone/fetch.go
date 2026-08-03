package clone

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
)

const (
	maxFetchAttempts = 4
	maxPageBodyBytes = 16 << 20
)

// fetchClass records whether an HTTP response is sufficient to feed directly
// into the normal rewrite pipeline, or must be rendered in a browser first.
type fetchClass uint8

const (
	fetchUsableStatic fetchClass = iota
	fetchNeedsBrowser
)

type fetchedPage struct {
	HTML     string
	FinalURL string
	Class    fetchClass
}

type fetchStatusError struct {
	StatusCode int
	Status     string
	RetryAfter time.Duration
}

func (e *fetchStatusError) Error() string {
	if e.Status != "" {
		return "HTTP " + e.Status
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

type fetchNotHTMLError struct{ ContentType string }

func (e *fetchNotHTMLError) Error() string {
	return fmt.Sprintf("not an HTML page (%s)", e.ContentType)
}

// fetchValidationError means HTTP reached an HTML response but its static
// representation is unsafe to use as a page snapshot. Auto mode may still ask
// the browser for a DOM snapshot in that case.
type fetchValidationError struct{ message string }

func (e *fetchValidationError) Error() string { return e.message }

// fetchPage performs a bounded, retrying page request. It intentionally shares
// no browser state: auto capture can make a decision before Chrome is started.
func fetchPage(ctx context.Context, client *http.Client, rawURL, userAgent string, emit func(Event)) (fetchedPage, error) {
	if client == nil {
		client = http.DefaultClient
	}
	var last error
	for attempt := 1; attempt <= maxFetchAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return fetchedPage{}, err
		}
		emitFetch(emit, rawURL, fmt.Sprintf("HTTP fetch attempt %d/%d", attempt, maxFetchAttempts))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return fetchedPage{}, err
		}
		if userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		resp, err := client.Do(req)
		if err == nil {
			result, fetchErr := readFetchedPage(resp)
			err = fetchErr
			if err == nil {
				return result, nil
			}
		} else if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
			return fetchedPage{}, ctx.Err()
		}
		last = err
		if attempt == maxFetchAttempts || !isRetryableFetchError(err) {
			return fetchedPage{}, err
		}
		delay := retryDelay(err, attempt)
		emitFetch(emit, rawURL, fmt.Sprintf("retrying HTTP fetch after %s", delay))
		if !waitContext(ctx, delay) {
			return fetchedPage{}, ctx.Err()
		}
	}
	return fetchedPage{}, last
}

func readFetchedPage(resp *http.Response) (fetchedPage, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fetchedPage{}, &fetchStatusError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
	}
	contentType := resp.Header.Get("Content-Type")
	if !isFetchHTML(contentType) {
		return fetchedPage{}, &fetchNotHTMLError{ContentType: contentType}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBodyBytes+1))
	if err != nil {
		return fetchedPage{}, fmt.Errorf("read page body: %w", err)
	}
	if len(body) > maxPageBodyBytes {
		return fetchedPage{}, &fetchValidationError{message: fmt.Sprintf("page body exceeds %d MiB", maxPageBodyBytes>>20)}
	}
	return fetchedPage{
		HTML:     string(body),
		FinalURL: resp.Request.URL.String(),
		Class:    classifyFetchedHTML(string(body)),
	}, nil
}

func isFetchHTML(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(contentType, ';'); i >= 0 {
		contentType = strings.TrimSpace(contentType[:i])
	}
	return contentType == "text/html" || contentType == "application/xhtml+xml"
}

// classifyFetchedHTML spots the common server-rendered shell: a nearly empty
// body whose real content is expected to arrive through JavaScript.
func classifyFetchedHTML(source string) fetchClass {
	if strings.TrimSpace(source) == "" || !strings.Contains(strings.ToLower(source), "<body") {
		return fetchNeedsBrowser
	}
	root, err := html.Parse(strings.NewReader(source))
	if err != nil || root == nil {
		return fetchNeedsBrowser
	}
	body := findElement(root, "body")
	if body == nil {
		return fetchNeedsBrowser
	}
	visible, appRoot, scripts := inspectBody(body)
	if visible == 0 && !hasStaticMedia(body) {
		return fetchNeedsBrowser
	}
	if visible < 80 && appRoot && scripts {
		return fetchNeedsBrowser
	}
	return fetchUsableStatic
}

// hasStaticMedia distinguishes a structurally empty app shell from a static
// page whose useful content is non-textual, such as a diagram-only page.
func hasStaticMedia(node *html.Node) bool {
	if node.Type == html.ElementNode {
		switch strings.ToLower(node.Data) {
		case "img", "picture", "svg", "video", "audio", "canvas", "iframe", "object", "embed":
			return true
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if hasStaticMedia(child) {
			return true
		}
	}
	return false
}

func findElement(node *html.Node, name string) *html.Node {
	if node.Type == html.ElementNode && strings.EqualFold(node.Data, name) {
		return node
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, name); found != nil {
			return found
		}
	}
	return nil
}

func inspectBody(node *html.Node) (visibleRunes int, appRoot, scripts bool) {
	var walk func(*html.Node, bool)
	walk = func(current *html.Node, hidden bool) {
		nextHidden := hidden || (current.Type == html.ElementNode && (current.Data == "script" || current.Data == "style" || current.Data == "noscript"))
		if current.Type == html.TextNode && !nextHidden {
			for _, r := range current.Data {
				if !unicode.IsSpace(r) {
					visibleRunes++
				}
			}
		}
		if current.Type == html.ElementNode {
			if current.Data == "script" {
				scripts = true
			}
			for _, attr := range current.Attr {
				if strings.EqualFold(attr.Key, "id") {
					switch strings.ToLower(attr.Val) {
					case "app", "root", "__next":
						appRoot = true
					}
				}
			}
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			walk(child, nextHidden)
		}
	}
	walk(node, false)
	return visibleRunes, appRoot, scripts
}

func isRetryableFetchError(err error) bool {
	var status *fetchStatusError
	if errors.As(err, &status) {
		switch status.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
			http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}
	var networkErr net.Error
	return errors.As(err, &networkErr) && networkErr.Timeout()
}

func retryDelay(err error, attempt int) time.Duration {
	var status *fetchStatusError
	if errors.As(err, &status) && status.RetryAfter > 0 {
		return status.RetryAfter
	}
	return time.Duration(attempt) * 100 * time.Millisecond
}

func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func waitContext(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func emitFetch(emit func(Event), rawURL, message string) {
	if emit != nil {
		emit(Event{Stage: "http", URL: rawURL, Message: message})
	}
}
