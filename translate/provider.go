package translate

import "context"

// PromptVersion invalidates caches whenever translation instructions change.
const PromptVersion = "kage-translate-v1"

// BatchResult contains validated translations and the actual HTTP-attempt count.
type BatchResult struct {
	Translations map[string]string
	APIRequests  int
}

// Provider translates protected text segments without receiving page HTML.
type Provider interface {
	Translate(ctx context.Context, segments []Segment, target string, glossary Glossary) (BatchResult, error)
}

// ProviderErrorKind is a sanitized provider failure classification.
type ProviderErrorKind string

const (
	ProviderErrorAuthentication     ProviderErrorKind = "authentication"
	ProviderErrorRequestValidation  ProviderErrorKind = "request_validation"
	ProviderErrorTransient          ProviderErrorKind = "transient"
	ProviderErrorResponseValidation ProviderErrorKind = "response_validation"
)

// ProviderError intentionally excludes credentials, request text, and response bodies.
type ProviderError struct {
	Kind ProviderErrorKind
}

func (err *ProviderError) Error() string {
	switch err.Kind {
	case ProviderErrorAuthentication:
		return "translation provider authentication failed"
	case ProviderErrorRequestValidation:
		return "translation provider rejected the request"
	case ProviderErrorTransient:
		return "translation provider remained unavailable after retries"
	case ProviderErrorResponseValidation:
		return "translation provider returned an invalid response"
	default:
		return "translation provider failed"
	}
}
