package decisions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const MaxBody = 32 << 20

func isRaven(model string) bool {
	return model == "langchain/raven-1" || model == "langchain/raven-1:free"
}

func questionLimit(model string) int {
	if isRaven(model) {
		return 10
	}
	return 32
}

// Frame turns a native request into the input + question array required by CPA.
// This adapter runs before CPA selects a provider, so its allowlist is mandatory.
func Frame(raw []byte, allowed []string) ([]byte, error) {
	var native struct {
		Model     string                     `json:"model"`
		State     json.RawMessage            `json:"state"`
		Questions map[string]json.RawMessage `json:"questions"`
		Images    json.RawMessage            `json:"images"`
		Assets    json.RawMessage            `json:"assets"`
		Stream    bool                       `json:"stream"`
	}
	if len(raw) > MaxBody || json.Unmarshal(raw, &native) != nil || native.Stream || len(native.State) == 0 || bytes.Equal(native.State, []byte("null")) {
		return nil, errors.New("expected a non-streaming System One request with model, state and named questions")
	}
	if native.Model == "" || !slices.Contains(allowed, native.Model) {
		return nil, errors.New("model not allowed by the System One adapter")
	}
	if limit := questionLimit(native.Model); len(native.Questions) == 0 || len(native.Questions) > limit {
		return nil, fmt.Errorf("expected 1-%d named questions", limit)
	}
	type named struct {
		Name     string          `json:"name"`
		Question json.RawMessage `json:"question"`
	}
	questions := make([]named, 0, len(native.Questions))
	for name, q := range native.Questions {
		questions = append(questions, named{name, q})
	}
	sort.Slice(questions, func(i, j int) bool { return questions[i].Name < questions[j].Name })
	return json.Marshal(map[string]any{"model": native.Model, "input": native.State, "questions": questions, "systemone": true, "images": native.Images, "assets": native.Assets})
}

type item struct {
	Name         string         `json:"name"`
	Type         string         `json:"type"`
	Instructions any            `json:"instructions,omitempty"`
	Criteria     any            `json:"criteria,omitempty"`
	Choices      []choice       `json:"choices,omitempty"`
	Levels       []level        `json:"levels,omitempty"`
	Question     map[string]any `json:"question,omitempty"`
}

type choice struct {
	Value       any `json:"value"`
	Description any `json:"description,omitempty"`
}

type level struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type binding struct {
	key, name, kind string
	values          []any
	levels          []level
}

// Request is the entire upstream envelope. Never copy client routing options,
// arbitrary request parameters, or CPA's private framing fields into it.
type Request struct {
	Model     string                    `json:"model"`
	State     any                       `json:"state"`
	Questions map[string]map[string]any `json:"questions"`
	Assets    map[string]map[string]any `json:"assets,omitempty"`
	Provider  struct {
		AllowFallbacks bool `json:"allow_fallbacks"`
	} `json:"provider"`
	native bool
	order  []binding
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Preserve numeric tool arguments, choice values and evidence offsets exactly.
func decode(raw []byte, dst any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(dst) != nil {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

type envelope struct {
	Model     string                    `json:"model"`
	Input     any                       `json:"input"`
	Questions []item                    `json:"questions"`
	Native    bool                      `json:"systemone"`
	Images    []string                  `json:"images"`
	Assets    map[string]map[string]any `json:"assets"`
	Stream    bool                      `json:"stream"`
}

func parse(raw []byte, model string, limit int) (*envelope, error) {
	var src envelope
	if len(raw) > MaxBody || !decode(raw, &src) || src.Stream || model == "" || src.Model != model {
		return nil, errors.New("expected a non-streaming Decisions request for the authorized model")
	}
	if len(src.Questions) == 0 || len(src.Questions) > limit {
		return nil, fmt.Errorf("expected 1-%d questions", limit)
	}
	switch src.Input.(type) {
	case string, []any, map[string]any:
	default:
		return nil, errors.New("expected string, object or array input")
	}
	return &src, nil
}

func Translate(raw []byte, model string, modalities []string) (*Request, error) {
	src, err := parse(raw, model, questionLimit(model))
	if err != nil {
		return nil, err
	}
	raven := isRaven(model)
	jev := strings.HasPrefix(strings.TrimPrefix(model, "~"), "typesafe/jev-")
	if raven && !trajectory(src.Input) {
		return nil, errors.New("Raven requires a trajectory array or an object containing messages, input or steps")
	}
	r := &Request{Model: model, State: src.Input, native: src.Native, Assets: src.Assets,
		Questions: make(map[string]map[string]any, len(src.Questions)), order: make([]binding, 0, len(src.Questions))}
	// Only Jev's OMP format uses flattened content. Other models can address
	// the original fields by path, including tool calls, results and wrappers.
	if jev && !src.Native {
		var err error
		r.State, err = decisionState(src.Input)
		if err != nil {
			return nil, err
		}
	}
	if len(src.Images) != 0 {
		parts, ok := r.State.([]any)
		if !ok {
			parts = []any{r.State}
		}
		for _, url := range src.Images {
			parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
		}
		r.State = parts
	}
	media := mediaPolicy{modalities: modalities, resize: jev}
	if src.Native && jev {
		for _, q := range src.Questions {
			if q.Question["type"] == "box" {
				media.noPadding = true
			}
		}
	}
	if raven {
		media.modalities = nil
	}
	if err := media.assets(r.Assets); err != nil {
		return nil, err
	}
	if err := media.check(r.State, 0); err != nil {
		return nil, err
	}

	// Some providers expect specific keys. Reserve all original names before
	// generating portable aliases for names that would fail key validation.
	seen := make(map[string]bool, len(src.Questions))
	for _, q := range src.Questions {
		if strings.TrimSpace(q.Name) == "" || seen[q.Name] {
			return nil, errors.New("question names must be nonempty and unique")
		}
		seen[q.Name] = true
	}
	next := 0
	for _, q := range src.Questions {
		b := binding{key: q.Name, name: q.Name}
		if !identifier.MatchString(q.Name) {
			for seen[b.key] {
				b.key = "q" + strconv.Itoa(next)
				next++
			}
		}
		out := q.Question
		if !src.Native {
			var err error
			out, b.values, err = convert(q)
			b.levels = q.Levels
			if err != nil {
				return nil, err
			}
		}
		b.kind, _ = out["type"].(string)
		if b.kind == "predicate" {
			b.kind = "noul"
			out["type"] = b.kind
		}
		if b.kind == "" {
			return nil, errors.New("missing decision question type")
		}
		if raven {
			if err := ravenQuestion(b.kind, out["criteria"]); err != nil {
				return nil, err
			}
		}
		if err := media.question(out); err != nil {
			return nil, err
		}
		r.Questions[b.key] = out
		r.order = append(r.order, b)
	}
	return r, nil
}

// Validate the envelope, not a single provider's message dialect. A Responses
// tool call, for instance, has a type but need not have a role or content.
func trajectory(input any) bool {
	if wrapper, ok := input.(map[string]any); ok {
		for _, key := range []string{"messages", "input", "steps"} {
			if items, exists := wrapper[key]; exists {
				if text, ok := items.(string); key == "input" && ok {
					return strings.TrimSpace(text) != ""
				}
				input = items
				break
			}
		}
	}
	items, _ := input.([]any)
	for _, item := range items {
		m, _ := item.(map[string]any)
		role, _ := m["role"].(string)
		kind, _ := m["type"].(string)
		source, _ := m["source"].(string)
		if role == "" && source == "" {
			switch kind {
			case "", "input_text", "output_text", "text":
				return false
			}
		}
	}
	return len(items) != 0
}

func ravenQuestion(kind string, criteria any) error {
	switch kind {
	case "noul":
		if criteria != nil {
			options, _ := criteria.(map[string]any)
			_, yes := options["true"]
			_, no := options["false"]
			if len(options) != 2 || !yes || !no {
				return errors.New("Raven noul criteria must describe true and false")
			}
		}
	case "choice":
		options, _ := criteria.(map[string]any)
		if len(options) < 2 || len(options) > 16 {
			return errors.New("Raven choice requires 2-16 options")
		}
	case "score":
		levels, _ := criteria.([]any)
		if len(levels) < 2 || len(levels) > 16 {
			return errors.New("Raven score requires 2-16 levels")
		}
	default:
		return errors.New("Raven supports only noul, choice and score")
	}
	return nil
}

func (q item) validate() error {
	switch q.Type {
	case "predicate", "noul":
	case "choice":
		if len(q.Choices) < 2 {
			return errors.New("choice requires at least two options")
		}
		seen := make(map[string]bool, len(q.Choices))
		for _, opt := range q.Choices {
			switch opt.Value.(type) {
			case string, bool, json.Number:
			default:
				return errors.New("invalid choice value")
			}
			label := fmt.Sprint(opt.Value)
			if seen[label] || strings.TrimSpace(label) == "" {
				return errors.New("expected unique nonempty choice values")
			}
			seen[label] = true
		}
	case "score":
		if len(q.Levels) < 2 {
			return errors.New("score requires at least two levels")
		}
		for _, l := range q.Levels {
			if l.Label == "" {
				return errors.New("empty score level")
			}
		}
	default:
		return errors.New("expected predicate, choice or score")
	}
	return nil
}

func convert(q item) (map[string]any, []any, error) {
	if err := q.validate(); err != nil {
		return nil, nil, err
	}
	out := map[string]any{"type": q.Type}
	if q.Instructions != nil {
		out["instructions"] = q.Instructions
	}
	var values []any
	switch q.Type {
	case "predicate", "noul":
		out["type"] = "noul"
		if q.Criteria != nil {
			out["criteria"] = q.Criteria
		}
	case "choice":
		criteria := make(map[string]any, len(q.Choices))
		values = make([]any, 0, len(q.Choices))
		for _, opt := range q.Choices {
			criteria[fmt.Sprint(opt.Value)] = opt.Description
			values = append(values, opt.Value)
		}
		out["criteria"] = criteria
	case "score":
		labels := make([]any, len(q.Levels))
		values = make([]any, len(q.Levels))
		for i, level := range q.Levels {
			guidance := level.Label
			if level.Description != "" {
				guidance += ": " + level.Description
			}
			labels[i], values[i] = guidance, i
		}
		out["criteria"] = labels
	}
	return out, values, nil
}
