package decisions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"
)

func TestOpenAISystemOne(t *testing.T) {
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(imageBytes.Bytes())
	raw := []byte(`{"model":"judge","state":{"task":"classify"},"images":["` + url + `"],"questions":{"a":{"type":"noul","instructions":"Red?"},"b":{"type":"choice","criteria":{"red":"warm","blue":"cool"}},"c":{"type":"score","criteria":["no","yes"]}}}`)
	frame, err := Frame(raw, []string{"judge"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenAI(frame, "judge", withImages, true)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(r)
	if err != nil || !bytes.Contains(body, []byte(`"image_url":"`+url+`"`)) || !bytes.Contains(body, []byte(`"type":"input_image"`)) || !bytes.Contains(body, []byte(`\"task\":\"classify\"`)) || r.Questions[0].Type != "predicate" || r.Questions[1].Choices[0].Description != "cool" || r.Questions[2].Levels[1].Label != "yes" {
		t.Fatal(string(body), err)
	}
	result, err := r.Answers([]byte(`{"answers":[{"name":"a","type":"predicate","probability":0.9},{"name":"b","type":"choice","choice":"red","probabilities":[{"value":"red","probability":1},{"value":"blue","probability":0}]},{"name":"c","type":"score","score":1,"probabilities":[{"value":0,"label":"no","probability":0},{"value":1,"label":"yes","probability":1}]}],"usage":{"input_tokens":14}}`))
	if err != nil || !bytes.Contains(result, []byte(`"a":{"noul":0.9,"type":"noul"}`)) || !bytes.Contains(result, []byte(`"probabilities":{"blue":0,"red":1}`)) || !bytes.Contains(result, []byte(`"probabilities":{"0":0,"1":1}`)) || !bytes.Contains(result, []byte(`"input_tokens":14`)) {
		t.Fatal(string(result), err)
	}
	if _, err = OpenAI(frame, "judge", []string{"text"}, false); err == nil {
		t.Fatal("accepted image for text-only credential")
	}
	if _, err = OpenAI(bytes.Replace(frame, []byte(`"`+url+`"`), []byte(`"`+strings.Repeat(url+`","`, 4)+url+`"`), 1), "judge", withImages, true); err == nil {
		t.Fatal("accepted five images")
	}
}

func TestProviderSpecificOptions(t *testing.T) {
	const raw = `{"model":"judge","input":"test","questions":[{"type":"predicate","name":"ok","levels":[{"label":"unused"}]}]}`
	r, err := Translate([]byte(raw), "judge", nil)
	if err != nil || r.Questions["ok"]["type"] != "noul" {
		t.Fatal("OpenRouter should ignore unused levels", err)
	}
	if _, err := OpenAI([]byte(raw), "judge", nil, false); err == nil {
		t.Fatal("sent unrelated options to OpenAI")
	}
	frame, err := Frame([]byte(`{"model":"judge","state":"test","questions":{"color":{"type":"choice","criteria":{"red":"warm","blue":"cool"}}}}`), []string{"judge"})
	if err != nil {
		t.Fatal(err)
	}
	request, err := OpenAI(frame, "judge", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	out, err := request.Answers([]byte(`{"answers":[{"name":"color","type":"choice","choice":"blue","probabilities":[]}]}`))
	if err != nil || string(out) != `{"answers":{"color":{"choice":"blue","type":"choice"}}}` {
		t.Fatal(string(out), err)
	}
}
func TestOpenAIQuestionValidation(t *testing.T) {
	const valid = `{"model":"judge","input":"ok","questions":[{"type":"score","name":"a","levels":[{"label":"No"},{"label":"Yes","description":"All tests passed"}]}]}`
	r, err := OpenAI([]byte(valid), "judge", nil, true)
	if err != nil || r.Questions[0].Levels[1].Description != "All tests passed" {
		t.Fatal(err)
	}
	for _, invalid := range []string{`[]`, `[{"name":"b","type":"score","score":1}]`, `[{"name":"a","type":"predicate","probability":1}]`, `[{"name":"a","type":"score","score":2}]`, `[{"name":"a","type":"score","score":1,"probabilities":[{"value":0,"probability":0},{"value":0,"probability":1}]}]`} {
		if _, err = r.Answers([]byte(`{"answers":` + invalid + `}`)); err == nil {
			t.Fatal(invalid)
		}
	}
	for _, invalid := range []string{strings.Replace(valid, `"ok"`, `"`+strings.Repeat("x", 100001)+`"`, 1), strings.Replace(valid, `"ok"`, `[{"type":"input_image","image_url":"https://example.org/private"}]`, 1), strings.Replace(valid, `"judge"`, `"other"`, 1), strings.Replace(valid, `"questions":`, `"stream":true,"questions":`, 1)} {
		if _, err = OpenAI([]byte(invalid), "judge", withImages, true); err == nil {
			t.Fatal("accepted invalid request")
		}
	}
}
