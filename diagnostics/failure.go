package diagnostics

import (
	"errors"
	"time"
)

type Stage string

const (
	StageProbe     Stage = "probe"
	StageDownload  Stage = "download"
	StageRender    Stage = "render"
	StageParse     Stage = "parse"
	StageContent   Stage = "content_scope"
	StageTranslate Stage = "translate"
	StageValidate  Stage = "response_validation"
	StageWrite     Stage = "write"
	StageVerify    Stage = "verify"
)

type Attempt struct {
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Count   int    `json:"count,omitempty"`
}

type Internal struct {
	CauseChain   []string          `json:"cause_chain,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	ResponseBody string            `json:"response_body,omitempty"`
}

type Failure struct {
	RunID            string    `json:"run_id"`
	Time             time.Time `json:"time"`
	URL              string    `json:"url,omitempty"`
	RelPath          string    `json:"rel_path,omitempty"`
	Stage            Stage     `json:"stage"`
	Code             string    `json:"code"`
	Subcode          string    `json:"subcode,omitempty"`
	Message          string    `json:"message"`
	Cause            string    `json:"cause,omitempty"`
	HTTPStatus       int       `json:"http_status,omitempty"`
	ResponseLength   int       `json:"response_length,omitempty"`
	ResponsePreview  string    `json:"response_preview,omitempty"`
	Retryable        bool      `json:"retryable"`
	Attempts         []Attempt `json:"attempts,omitempty"`
	Advice           []string  `json:"advice,omitempty"`
	PublicReportPath string    `json:"public_report_path,omitempty"`
	DiagnosticPath   string    `json:"diagnostic_path,omitempty"`
	Internal         *Internal `json:"-"`
}

type Sink interface {
	Record(Failure) (Failure, error)
}

// CauseChain returns no more than 16 distinct, credential-redacted error texts.
func CauseChain(err error) []string {
	const maxCauses = 16
	chain := make([]string, 0, maxCauses)
	seen := make(map[string]struct{}, maxCauses)
	for err != nil && len(chain) < maxCauses {
		text := Redact(err.Error())
		if _, ok := seen[text]; !ok {
			chain = append(chain, text)
			seen[text] = struct{}{}
		}
		err = errors.Unwrap(err)
	}
	return chain
}
