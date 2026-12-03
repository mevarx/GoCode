package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mevarx/Perrin/internal/tools"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	maxWorkerSchemaBytes = 16 << 10
	maxWorkerFinalBytes  = 96 << 10
	maxWorkerJSONDepth   = 64
	workerSchemaURL      = "https://perrin.invalid/worker-result.json"
)

// WorkerResultError describes a failed structured handoff. Path is an
// instance JSON Pointer. An empty path identifies the root value.
type WorkerResultError struct {
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Path    *string `json:"path,omitempty"`
	Keyword string  `json:"keyword,omitempty"`
}

type workerResultContract struct {
	raw    json.RawMessage
	schema *jsonschema.Schema
}

func compileWorkerResultSchema(raw json.RawMessage) (*workerResultContract, *WorkerResultError) {
	if len(raw) == 0 {
		return nil, nil
	}
	badSchema := func(message string) (*workerResultContract, *WorkerResultError) {
		return nil, &WorkerResultError{Code: "invalid_schema", Message: boundedWorkerText(message, 1000)}
	}
	if len(raw) > maxWorkerSchemaBytes {
		return badSchema("Result schema exceeds 16 KiB.")
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return badSchema("Result schema must be one JSON object.")
	}
	if _, ok := doc.(map[string]any); !ok {
		return badSchema("Result schema must be a JSON object.")
	}
	if err := checkWorkerJSONLimits(doc, 0); err != nil {
		return badSchema(err.Error())
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	// The schema may reference itself and bundled metaschemas. Disable
	// default file loading as well as HTTP and other external resolution.
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	if err := compiler.AddResource(workerSchemaURL, doc); err != nil {
		return badSchema(err.Error())
	}
	schema, err := compiler.Compile(workerSchemaURL)
	if err != nil {
		return badSchema(err.Error())
	}
	canonical, err := json.Marshal(doc)
	if err != nil {
		return badSchema("Result schema could not be serialized as JSON.")
	}
	if len(canonical) > maxWorkerSchemaBytes {
		return badSchema("Serialized result schema exceeds 16 KiB.")
	}
	return &workerResultContract{raw: canonical, schema: schema}, nil
}

func (c *workerResultContract) validate(text string) (json.RawMessage, *WorkerResultError) {
	if len(text) > maxWorkerFinalBytes {
		return nil, &WorkerResultError{Code: "result_too_large", Message: "Worker result exceeds 96 KiB."}
	}
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(text))
	if err != nil {
		return nil, &WorkerResultError{Code: "invalid_json", Message: "Worker result must be one JSON value."}
	}
	if err := checkWorkerJSONLimits(value, 0); err != nil {
		return nil, &WorkerResultError{Code: "result_too_complex", Message: err.Error()}
	}
	if err := c.schema.Validate(value); err != nil {
		return nil, describeWorkerSchemaMismatch(err)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, &WorkerResultError{Code: "invalid_json", Message: "Worker result could not be serialized as JSON."}
	}
	// Structured tool data bypasses the text-result redactor. Validate the
	// publishable value too, since redaction can change schema-constrained fields.
	redacted, hits := tools.RedactToolOutput(string(canonical))
	if len(hits) > 0 {
		value, err = jsonschema.UnmarshalJSON(strings.NewReader(redacted))
		if err != nil || c.schema.Validate(value) != nil {
			return nil, &WorkerResultError{Code: "redaction_conflict", Message: "Credential redaction changed the result so it can no longer be published under this schema."}
		}
	}
	if len(redacted) > maxWorkerFinalBytes {
		return nil, &WorkerResultError{Code: "result_too_large", Message: "Serialized worker result exceeds 96 KiB."}
	}
	return json.RawMessage(redacted), nil
}

func describeWorkerSchemaMismatch(err error) *WorkerResultError {
	result := &WorkerResultError{Code: "schema_mismatch", Message: "Worker result does not match the schema."}
	var validation *jsonschema.ValidationError
	if !errors.As(err, &validation) {
		return result
	}
	for len(validation.Causes) > 0 {
		validation = validation.Causes[0]
	}
	var path strings.Builder
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	for _, token := range validation.InstanceLocation {
		path.WriteByte('/')
		path.WriteString(escape.Replace(token))
	}
	location := boundedWorkerText(path.String(), 512)
	result.Path = &location
	if keywordPath := validation.ErrorKind.KeywordPath(); len(keywordPath) > 0 {
		result.Keyword = boundedWorkerText(keywordPath[0], 128)
	}
	if result.Keyword != "" {
		result.Message = fmt.Sprintf("Worker result violates %s at JSON Pointer %q.", result.Keyword, location)
	}
	return result
}

// Bound recursion and the input to the validator's arbitrary-precision
// number arithmetic. Tiny JSON numbers can otherwise describe huge integers.
func checkWorkerJSONLimits(value any, depth int) error {
	if depth > maxWorkerJSONDepth {
		return fmt.Errorf("JSON nesting exceeds %d levels.", maxWorkerJSONDepth)
	}
	switch v := value.(type) {
	case map[string]any:
		for _, element := range v {
			if err := checkWorkerJSONLimits(element, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, element := range v {
			if err := checkWorkerJSONLimits(element, depth+1); err != nil {
				return err
			}
		}
	case json.Number:
		number := string(v)
		if len(number) > 256 {
			return errors.New("JSON number exceeds the precision limit.")
		}
		if idx := strings.IndexAny(number, "eE"); idx >= 0 {
			exp, err := strconv.Atoi(number[idx+1:])
			if err != nil || exp < -1024 || exp > 1024 {
				return errors.New("JSON number exceeds the exponent limit.")
			}
		}
	}
	return nil
}
