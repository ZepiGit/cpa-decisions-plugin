package decisions

import (
	"encoding/json"
	"errors"
	"fmt"
)

var errAnswer = errors.New("incomplete or invalid decision from Decisions provider")

// Answers checks question coverage and restores the caller's names, order and
// choice value types. Evidence, legends, usage and other response fields pass
// through unchanged, including on refusals.
func (r *Request) Answers(raw []byte) ([]byte, error) {
	var response map[string]json.RawMessage
	var answers map[string]map[string]any
	if json.Unmarshal(raw, &response) != nil || !decode(response["answers"], &answers) || len(answers) != len(r.order) {
		return nil, errAnswer
	}
	var ordered []map[string]any
	var named map[string]map[string]any
	if r.native {
		named = make(map[string]map[string]any, len(answers))
	} else {
		ordered = make([]map[string]any, 0, len(answers))
	}
	for _, b := range r.order {
		a := answers[b.key]
		if a == nil || a["type"] != b.kind && a["type"] != "refusal" {
			return nil, errAnswer
		}
		if a["type"] != "refusal" {
			if err := r.answer(b, a); err != nil {
				return nil, err
			}
		}
		if r.native {
			named[b.name] = a
		} else {
			a["name"] = b.name
			ordered = append(ordered, a)
		}
	}
	var err error
	if r.native {
		response["answers"], err = json.Marshal(named)
	} else {
		response["answers"], err = json.Marshal(ordered)
	}
	if err != nil {
		return nil, errAnswer
	}
	return json.Marshal(response)
}

func inRange(value any, high int) bool {
	n, ok := value.(json.Number)
	if !ok {
		return false
	}
	f, err := n.Float64()
	return err == nil && f >= 0 && f <= float64(high)
}

func (r *Request) answer(b binding, a map[string]any) error {
	criteria := r.Questions[b.key]["criteria"]
	switch b.kind {
	case "noul":
		if !inRange(a["noul"], 1) {
			return errAnswer
		}
		if !r.native {
			a["type"], a["probability"] = "predicate", a["noul"]
			delete(a, "noul")
		}
		return nil
	case "choice":
		options, _ := criteria.(map[string]any)
		choice, ok := a["choice"].(string)
		if _, exists := options[choice]; !ok || !exists {
			return errAnswer
		}
	case "score":
		levels, _ := criteria.([]any)
		if !inRange(a["score"], len(levels)-1) {
			return errAnswer
		}
	default:
		// Provider-specific native answer fields stay in their original form.
		return nil
	}
	if r.native {
		return nil
	}
	// Some providers only report the winner or expected score. Do not invent
	// a distribution, but validate a supplied one before mapping its entries.
	var entries []map[string]any
	probs, present := a["probabilities"]
	distribution, _ := probs.(map[string]any)
	if present {
		if len(distribution) != len(b.values) {
			return errAnswer
		}
		entries = make([]map[string]any, 0, len(b.values))
	}
	for i, value := range b.values {
		key := fmt.Sprint(value)
		if b.kind == "choice" && a["choice"] == key {
			a["choice"] = value
		}
		if present {
			if !inRange(distribution[key], 1) {
				return errAnswer
			}
			entry := map[string]any{"value": value, "probability": distribution[key]}
			if b.kind == "score" {
				entry["label"] = b.levels[i].Label
			}
			entries = append(entries, entry)
		}
	}
	if present {
		a["probabilities"] = entries
	}
	return nil
}
