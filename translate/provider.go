package translate

import (
	"context"

	"github.com/tamnd/kage/diagnostics"
)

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
	Kind    ProviderErrorKind
	Failure diagnostics.Failure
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

// Diagnostic returns the structured, sanitized failure details for reporting.
func (err *ProviderError) Diagnostic() diagnostics.Failure {
	return err.Failure
}

const (
	ResponseNotJSON            = "not_json"
	ResponseJSONSyntax         = "json_syntax_error"
	ResponseMissingField       = "missing_field"
	ResponseItemCountMismatch  = "item_count_mismatch"
	ResponseUnknownDuplicateID = "unknown_or_duplicate_id"
	ResponseEmptyTranslation   = "empty_translation"
	ResponseProtectedMarker    = "protected_marker_mismatch"
	ResponseModelRefusal       = "model_refusal"
)
