package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func object(properties map[string]any) map[string]any {
	required := make([]string, 0, len(properties))
	for name := range properties {
		required = append(required, name)
	}
	sort.Strings(required)
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}
func array(item any) map[string]any        { return map[string]any{"type": "array", "items": item} }
func text() map[string]any                 { return map[string]any{"type": "string", "minLength": 1} }
func enum(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
func Schema(role string) map[string]any {
	switch role {
	case "planner":
		return object(map[string]any{"plan_markdown": text(), "blockers": array(text())})
	case "author":
		return object(map[string]any{"summary": text(), "blockers": array(text()), "commit_message": text()})
	case "adjudicator":
		return object(map[string]any{"target_version": text(), "decisions": array(object(map[string]any{"finding_id": text(), "verdict": enum("confirmed", "disproved", "minor", "unresolved"), "evidence": text()}))})
	case "diagnostician":
		return object(map[string]any{"category": enum("implementation", "plan", "environment", "provider", "unknown"), "facts": array(text()), "evidence": array(text()), "next_step": text(), "confidence": enum("high", "medium", "low")})
	default:
		return object(map[string]any{"target_version": text(), "complete": map[string]any{"type": "boolean"}, "findings": array(object(map[string]any{"title": text(), "severity": enum("major", "minor"), "location": text(), "scenario": text(), "impact": text(), "evidence": text(), "suggested_fix": text(), "origin": enum("introduced", "preexisting_required", "preexisting_unrelated", "specification"), "scope_reason": text()})), "incomplete_reasons": array(text()), "assessment": text()})
	}
}
func Validate(role, target string, data []byte) (map[string]any, error) {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid_output: %w", err)
	}
	c := jsonschema.NewCompiler()
	encoded, err := json.Marshal(Schema(role))
	if err != nil {
		return nil, err
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	if err = c.AddResource("urn:reviewloop:result", document); err != nil {
		return nil, err
	}
	schema, err := c.Compile("urn:reviewloop:result")
	if err != nil {
		return nil, err
	}
	if err = schema.Validate(value); err != nil {
		return nil, fmt.Errorf("invalid_output: %w", err)
	}
	result := value.(map[string]any)
	if actual, ok := result["target_version"]; ok && actual != target {
		return nil, fmt.Errorf("invalid_output: чужой target_version")
	}
	if strings.HasPrefix(role, "review_") {
		complete := result["complete"].(bool)
		reasons := result["incomplete_reasons"].([]any)
		if complete && len(reasons) != 0 || !complete && len(reasons) == 0 {
			return nil, fmt.Errorf("invalid_output: complete не соответствует incomplete_reasons")
		}
	}
	return result, nil
}
