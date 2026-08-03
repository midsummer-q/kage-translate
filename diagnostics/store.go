package diagnostics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	maxPublicRecord   = 1 << 20
	maxInternalRecord = 16 << 20
)

// PublicReportReference validates the only path form that may cross into
// publishable reports or terminal output. It deliberately accepts no platform
// path syntax, percent encoding, private components, or traversal.
func PublicReportReference(value string) string {
	if value == "" || strings.ContainsAny(value, `\\:%`) || strings.HasPrefix(value, "/") || strings.Contains(value, "//") {
		return ""
	}
	parts := strings.Split(value, "/")
	if len(parts) < 3 || parts[0] != "reports" || parts[1] != "errors" {
		return ""
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".kage") || strings.EqualFold(part, "_kage") {
			return ""
		}
		for _, character := range part {
			if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '.' || character == '_' || character == '-') {
				return ""
			}
		}
	}
	return value
}

type Store struct {
	PublicRoot   string
	InternalRoot string
	Now          func() time.Time
}

type internalRecord struct {
	Failure  Failure            `json:"failure"`
	Internal *persistedInternal `json:"internal,omitempty"`
}

type persistedInternal struct {
	CauseChain   []string          `json:"cause_chain,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	ResponseBody json.RawMessage   `json:"response_body,omitempty"`
}

// Record atomically stores redacted public and internal forms of a failure.
func (s *Store) Record(f Failure) (Failure, error) {
	if s.PublicRoot == "" || s.InternalRoot == "" {
		return Failure{}, errors.New("diagnostic roots are required")
	}
	if Redact(s.PublicRoot) != s.PublicRoot || Redact(s.InternalRoot) != s.InternalRoot {
		return Failure{}, errors.New("diagnostic roots must not contain credentials")
	}
	overlaps, err := rootsOverlap(s.PublicRoot, s.InternalRoot)
	if err != nil {
		return Failure{}, err
	}
	if overlaps {
		return Failure{}, errors.New("public and internal diagnostic roots must not overlap")
	}
	if f.Internal != nil && f.Internal.ResponseBody != "" && !isInternalResponseRoot(s.InternalRoot) {
		return Failure{}, errors.New("response bodies require a .kage/diagnostics internal root")
	}
	if err := secureMkdirAll(s.PublicRoot); err != nil {
		return Failure{}, err
	}
	if err := secureMkdirAll(s.InternalRoot); err != nil {
		return Failure{}, err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	if f.Time.IsZero() {
		f.Time = now().UTC()
	}
	f = sanitizeFailure(f)

	name := recordName(f)
	internalPath := filepath.Join(s.InternalRoot, name)
	// PublicReportPath crosses the public report boundary. It is a stable,
	// validated reference from the publish root, never the local write path.
	f.PublicReportPath = PublicReportReference(filepath.ToSlash(filepath.Join("reports", "errors", name)))
	f.DiagnosticPath = internalPath

	publicFailure := f
	publicFailure.Internal = nil
	// The internal path is a private-workspace capability and must never be
	// serialized into a public report. Keep it on f for the caller and the
	// private record below.
	publicFailure.DiagnosticPath = ""
	publicJSON, err := marshalBounded(publicFailure, maxPublicRecord)
	if err != nil {
		return Failure{}, err
	}
	internalJSON, err := marshalBounded(internalRecord{Failure: publicFailure, Internal: persistInternal(f.Internal)}, maxInternalRecord)
	if err != nil {
		return Failure{}, err
	}
	if err := writeAtomic(s.InternalRoot, name, internalJSON); err != nil {
		return Failure{}, err
	}
	if err := writeAtomic(s.PublicRoot, name, publicJSON); err != nil {
		return Failure{}, err
	}
	return f, nil
}

func sanitizeFailure(f Failure) Failure {
	f.RunID = Redact(f.RunID)
	f.URL = Redact(f.URL)
	f.RelPath = Redact(f.RelPath)
	f.Code = Redact(f.Code)
	f.Subcode = Redact(f.Subcode)
	f.Message = Redact(f.Message)
	f.Cause = Redact(f.Cause)
	f.ResponsePreview = Preview(f.ResponsePreview, 1024)
	f.Advice = redactStrings(f.Advice)
	for i := range f.Attempts {
		f.Attempts[i].Action = Redact(f.Attempts[i].Action)
		f.Attempts[i].Outcome = Redact(f.Attempts[i].Outcome)
	}
	if f.Internal != nil {
		f.Internal = &Internal{
			CauseChain:   redactStrings(f.Internal.CauseChain),
			Headers:      redactMap(f.Internal.Headers),
			ResponseBody: Redact(f.Internal.ResponseBody),
		}
	}
	return f
}

func redactStrings(values []string) []string {
	if values == nil {
		return nil
	}
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = Redact(value)
	}
	return result
}

func redactMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		redactedKey := Redact(key)
		if sensitiveFieldPattern.MatchString(key) {
			result[redactedKey] = "[REDACTED]"
			continue
		}
		result[redactedKey] = Redact(value)
	}
	return result
}

func persistInternal(value *Internal) *persistedInternal {
	if value == nil {
		return nil
	}
	body := json.RawMessage("null")
	if value.ResponseBody != "" {
		if json.Valid([]byte(value.ResponseBody)) {
			body = json.RawMessage(value.ResponseBody)
		} else {
			encoded, _ := json.Marshal(value.ResponseBody)
			body = encoded
		}
	}
	return &persistedInternal{
		CauseChain:   value.CauseChain,
		Headers:      value.Headers,
		ResponseBody: body,
	}
}

func recordName(f Failure) string {
	return strings.Join([]string{
		safePathPart(f.RunID),
		f.Time.UTC().Format("20060102T150405.000000000Z"),
		safePathPart(string(f.Stage)),
		safePathPart(f.Code),
	}, "-") + ".json"
}

func safePathPart(value string) string {
	if value == "" {
		return "unknown"
	}
	var out strings.Builder
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			out.WriteRune(r)
		} else {
			out.WriteByte('_')
		}
	}
	if out.Len() == 0 {
		return "unknown"
	}
	return out.String()
}

func marshalBounded(value any, maxBytes int) ([]byte, error) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal diagnostic record: %w", err)
	}
	encoded = append(encoded, '\n')
	if len(encoded) > maxBytes {
		return nil, errors.New("diagnostic record exceeds size limit")
	}
	return encoded, nil
}

func isInternalResponseRoot(root string) bool {
	clean := filepath.Clean(root)
	return filepath.Base(clean) == "diagnostics" && filepath.Base(filepath.Dir(clean)) == ".kage"
}

func rootsOverlap(first, second string) (bool, error) {
	firstAbs, err := filepath.Abs(first)
	if err != nil {
		return false, fmt.Errorf("resolve public diagnostic root: %w", err)
	}
	secondAbs, err := filepath.Abs(second)
	if err != nil {
		return false, fmt.Errorf("resolve internal diagnostic root: %w", err)
	}
	firstAbs = normalizePathForComparison(firstAbs)
	secondAbs = normalizePathForComparison(secondAbs)
	return pathContains(firstAbs, secondAbs) || pathContains(secondAbs, firstAbs), nil
}

func normalizePathForComparison(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func pathContains(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func writeAtomic(root, name string, data []byte) (err error) {
	if err := secureMkdirAll(root); err != nil {
		return err
	}
	temp, err := os.CreateTemp(root, ".diagnostic-*")
	if err != nil {
		return fmt.Errorf("create diagnostic temp file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(temp.Name())
		}
	}()
	if err = temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set diagnostic permissions: %w", err)
	}
	if _, err = temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write diagnostic record: %w", err)
	}
	if err = temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync diagnostic record: %w", err)
	}
	if err = temp.Close(); err != nil {
		return fmt.Errorf("close diagnostic record: %w", err)
	}
	if err = os.Rename(temp.Name(), filepath.Join(root, name)); err != nil {
		return fmt.Errorf("rename diagnostic record: %w", err)
	}
	return nil
}

func secureMkdirAll(root string) error {
	abs, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve diagnostic root: %w", err)
	}
	volume := filepath.VolumeName(abs)
	remainder := strings.TrimPrefix(abs, volume)
	current := volume
	if strings.HasPrefix(remainder, string(filepath.Separator)) {
		current += string(filepath.Separator)
	}
	for _, part := range strings.FieldsFunc(remainder, func(r rune) bool { return r == filepath.Separator || r == '/' || r == '\\' }) {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, fs.ErrNotExist) {
			if err := os.Mkdir(current, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("create diagnostic directory: %w", err)
			}
			info, statErr = os.Lstat(current)
		}
		if statErr != nil {
			return fmt.Errorf("inspect diagnostic directory: %w", statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("diagnostic root contains a symlink")
		}
		if !info.IsDir() {
			return errors.New("diagnostic root component is not a directory")
		}
	}
	return nil
}
