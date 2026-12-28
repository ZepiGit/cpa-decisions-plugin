package decisions

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Do not forward the client envelope: routing fields and System One framing
// are private to the proxy. The OpenAI wire format has no provider block.
type openAIRequest struct {
	Model     string `json:"model"`
	Input     any    `json:"input"`
	Questions []item `json:"questions"`
	native    bool
}

func OpenAI(raw []byte, model string, modalities []string, pro bool) (*openAIRequest, error) {
	src, err := parse(raw, model, 32)
	if err != nil {
		return nil, err
	}
	media := mediaPolicy{modalities: modalities, openAI: true}
	if pro {
		media.maxBytes = 5 << 20
	}
	input, err := openAIInput(src, media, pro)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(src.Questions))
	for i, q := range src.Questions {
		if src.Native {
			q, err = fromNative(q.Name, q.Question)
			if err != nil {
				return nil, err
			}
		} else if q.Question != nil {
			return nil, errors.New("unexpected System One question")
		}
		if q.Name == "" && !src.Native {
			q.Name = "question_" + strconv.Itoa(i+1)
		}
		if strings.TrimSpace(q.Name) == "" || seen[q.Name] {
			return nil, errors.New("question names must be nonempty and unique")
		}
		seen[q.Name] = true
		if q.Type == "noul" {
			q.Type = "predicate"
		}
		if pro && (len(q.Choices) > 50 || len(q.Levels) > 10) {
			return nil, errors.New("DecisionsAPI accepts up to 50 choices or 10 score levels")
		}
		if _, ok := q.Instructions.(string); !ok && q.Instructions != nil {
			return nil, errors.New("expected text instructions")
		}
		if q.Criteria != nil {
			return nil, errors.New("use instructions to describe predicate criteria")
		}
		if q.Type != "choice" && len(q.Choices) > 0 || q.Type != "score" && len(q.Levels) > 0 {
			return nil, errors.New("options do not match question type")
		}
		if err := q.validate(); err != nil {
			return nil, err
		}
		src.Questions[i] = q
	}
	return &openAIRequest{model, input, src.Questions, src.Native}, nil
}

// Preserve user-message boundaries. System One may also supply arbitrary JSON
// state, which is data, not additional instructions or a list of chat roles.
func openAIInput(src *envelope, media mediaPolicy, pro bool) (any, error) {
	var parts []any
	var messages []any
	if text, ok := src.Input.(string); ok {
		if text != "" && len(src.Images) == 0 && len(src.Assets) == 0 {
			if pro && utf8.RuneCountInString(text) > 100000 {
				return nil, errors.New("DecisionsAPI context exceeds 100000 characters")
			}
			return text, nil
		}
		if text != "" {
			parts = append(parts, map[string]any{"type": "input_text", "text": text})
		}
	} else if src.Native {
		data, err := json.Marshal(src.Input)
		if err != nil {
			return nil, err
		}
		parts = append(parts, map[string]any{"type": "input_text", "text": string(data)})
	} else {
		messages, _ = src.Input.([]any)
		if len(messages) == 0 {
			return nil, errors.New("expected text or user messages")
		}
		if first, _ := messages[0].(map[string]any); first["role"] == nil {
			parts, messages = messages, nil
		}
	}
	for _, url := range src.Images {
		parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
	}
	if len(src.Assets) != 0 {
		if !src.Native {
			return nil, errors.New("assets require System One framing")
		}
		if err := media.assets(src.Assets); err != nil {
			return nil, err
		}
		for _, name := range slices.Sorted(maps.Keys(src.Assets)) {
			a := src.Assets[name]
			format := a["format"].(string)
			if format == "jpg" {
				format = "jpeg"
			}
			parts = append(parts, map[string]any{"type": "input_text", "text": "Image asset: " + name}, map[string]any{"type": "input_image", "image_url": "data:image/" + format + ";base64," + a["data_base64"].(string)})
		}
	}
	if len(parts) != 0 {
		messages = append(messages, map[string]any{"role": "user", "content": parts})
	}
	if len(messages) == 0 {
		return nil, errors.New("empty decision input")
	}
	var characters, images int
	for _, msg := range messages {
		m, _ := msg.(map[string]any)
		if m["role"] != "user" || !simpleMessage(m) {
			return nil, errors.New("expected a user message with text or inline images")
		}
		if text, ok := m["content"].(string); ok {
			m["content"] = []any{map[string]any{"type": "input_text", "text": text}}
		}
		content := m["content"].([]any)
		for i, part := range content {
			if text, ok := part.(string); ok {
				content[i] = map[string]any{"type": "input_text", "text": text}
			}
			p, _ := content[i].(map[string]any)
			switch p["type"] {
			case "input_text", "text":
				text, ok := p["text"].(string)
				if !ok || len(p) != 2 {
					return nil, errors.New("invalid input text")
				}
				p["type"] = "input_text"
				if pro {
					characters += utf8.RuneCountInString(text)
				}
			case "input_image", "image_url":
				images++
				if pro && images > 4 {
					return nil, errors.New("DecisionsAPI accepts up to four images")
				}
				if err := media.imagePart(p); err != nil {
					return nil, err
				}
			default:
				return nil, errMedia
			}
		}
	}
	if pro && characters > 100000 {
		return nil, errors.New("DecisionsAPI context exceeds 100000 characters")
	}
	return messages, nil
}

func fromNative(name string, native map[string]any) (item, error) {
	kind, _ := native["type"].(string)
	q := item{Name: name, Type: kind, Instructions: native["instructions"]}
	if _, ok := q.Instructions.(string); !ok && q.Instructions != nil {
		return item{}, errors.New("expected text instructions")
	}
	for key := range native {
		if key != "type" && key != "instructions" && key != "criteria" {
			return item{}, errors.New("unsupported System One question field for OpenAI Decisions")
		}
	}
	options, _ := native["criteria"].(map[string]any)
	switch kind {
	case "predicate", "noul":
		if native["criteria"] != nil {
			yes, y := options["true"].(string)
			no, n := options["false"].(string)
			if !y || !n || len(options) != 2 {
				return item{}, errors.New("expected text criteria for true and false")
			}
			instructions, _ := q.Instructions.(string)
			q.Instructions = instructions + "\nTrue: " + yes + "\nFalse: " + no
		}
	case "choice":
		for _, key := range slices.Sorted(maps.Keys(options)) {
			q.Choices = append(q.Choices, choice{key, options[key]})
		}
	case "score":
		levels, _ := native["criteria"].([]any)
		for _, value := range levels {
			label, _ := value.(string)
			q.Levels = append(q.Levels, level{Label: label})
		}
	default:
		return item{}, errors.New("this endpoint supports only predicate, choice and score")
	}
	return q, nil
}

func (r *openAIRequest) Answers(raw []byte) ([]byte, error) {
	var result map[string]json.RawMessage
	var answers []map[string]any
	if json.Unmarshal(raw, &result) != nil || !decode(result["answers"], &answers) || len(answers) != len(r.Questions) {
		return nil, errAnswer
	}
	var named map[string]any
	if r.native {
		named = make(map[string]any, len(answers))
	}
	for i, a := range answers {
		q := r.Questions[i]
		if a["name"] != q.Name || a["type"] != q.Type && a["type"] != "refusal" {
			return nil, errAnswer
		}
		if a["type"] != "refusal" {
			switch q.Type {
			case "predicate":
				if !inRange(a["probability"], 1) {
					return nil, errAnswer
				}
				if r.native {
					a["type"], a["noul"] = "noul", a["probability"]
					delete(a, "probability")
				}
			case "choice":
				if !slices.ContainsFunc(q.Choices, func(c choice) bool { return c.Value == a["choice"] }) {
					return nil, errAnswer
				}
			case "score":
				if !inRange(a["score"], len(q.Levels)-1) {
					return nil, errAnswer
				}
			}
			entries, valid := a["probabilities"].([]any)
			if _, present := a["probabilities"]; present && !valid {
				return nil, errAnswer
			}
			if len(entries) == 0 && r.native {
				delete(a, "probabilities")
			}
			if len(entries) > 0 {
				if len(entries) != len(q.Choices)+len(q.Levels) {
					return nil, errAnswer
				}
				distribution := make(map[string]any, len(entries))
				for _, entry := range entries {
					p, _ := entry.(map[string]any)
					key := fmt.Sprint(p["value"])
					if distribution[key] != nil || !inRange(p["probability"], 1) {
						return nil, errAnswer
					}
					distribution[key] = p["probability"]
				}
				for _, c := range q.Choices {
					if distribution[fmt.Sprint(c.Value)] == nil {
						return nil, errAnswer
					}
				}
				for j := range q.Levels {
					if distribution[strconv.Itoa(j)] == nil {
						return nil, errAnswer
					}
				}
				if r.native {
					a["probabilities"] = distribution
				}
			}
		}
		if r.native {
			delete(a, "name")
			named[q.Name] = a
		}
	}
	if !r.native {
		return raw, nil
	}
	var err error
	result["answers"], err = json.Marshal(named)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
