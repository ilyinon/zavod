package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"reviewloop/internal/regression"
	"reviewloop/internal/review"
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
	ref := object(map[string]any{"path": text(), "line": map[string]any{"type": "integer", "minimum": 1}, "symbol": map[string]any{"type": "string"}})
	severity := enum("major", "minor")
	origin := enum("introduced", "preexisting_required", "preexisting_unrelated", "specification")
	switch role {
	case "workspace_reviewer":
		return object(map[string]any{"target_version": text(), "assessment": text(),
			"blockers":    array(object(map[string]any{"description": text(), "components": array(text())})),
			"resolutions": array(object(map[string]any{"id": text(), "component": text(), "evidence": text()})),
			"components":  array(object(map[string]any{"name": text(), "candidate": text(), "path": text(), "line": map[string]any{"type": "integer", "minimum": 1}, "reason": text()}))})
	case "test_generator":
		return object(map[string]any{"applicable": map[string]any{"type": "boolean"}, "source": map[string]any{"type": "string", "maxLength": 16384}, "reason": text()})
	case "planner":
		return object(map[string]any{"plan_markdown": text(), "blockers": array(text())})
	case "author":
		return object(map[string]any{"summary": text(), "blockers": array(text()), "commit_message": text()})
	case "adjudicator":
		return object(map[string]any{"target_version": text(), "decisions": array(object(map[string]any{"finding_id": text(), "severity": severity, "origin": origin, "refs": array(ref), "counterargument": text(), "evidence_level": enum("static", "reproduced"), "verdict": enum("confirmed", "disproved", "minor", "unresolved"), "evidence": text()}))})
	case "diagnostician":
		return object(map[string]any{"category": enum("implementation", "plan", "environment", "provider", "unknown"), "facts": array(text()), "evidence": array(text()), "next_step": text(), "confidence": enum("high", "medium", "low")})
	default:
		return object(map[string]any{"target_version": text(), "complete": map[string]any{"type": "boolean"}, "checks": array(object(map[string]any{"name": enum(review.Categories[role]...), "status": enum("passed", "failed", "not_applicable", "insufficient_evidence"), "reason": text(), "refs": array(ref)})), "findings": array(object(map[string]any{"check": text(), "title": text(), "severity": severity, "location": text(), "scenario": text(), "impact": text(), "evidence": text(), "suggested_fix": text(), "origin": origin, "scope_reason": text()})), "incomplete_reasons": array(text()), "assessment": text()})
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
	if role == "test_generator" {
		if result["applicable"].(bool) {
			if err := regression.Validate(result["source"].(string)); err != nil {
				return nil, fmt.Errorf("invalid_output: %w", err)
			}
		} else if result["source"] != "" {
			return nil, fmt.Errorf("invalid_output: source must be empty")
		}
	}
	if role == "adjudicator" || strings.HasPrefix(role, "review_") {
		if err := review.Validate(role, data); err != nil {
			return nil, fmt.Errorf("invalid_output: %w", err)
		}
	}
	return result, nil
}
