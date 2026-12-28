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

const jevModel = "~typesafe/jev-latest"

var withImages = []string{"text", "image"}

func TestDecisions(t *testing.T) {
	r, err := Translate([]byte(`{"model":"~typesafe/jev-latest","input":[{"role":"user","content":[{"type":"input_text","text":"Red"}]}],"questions":[{"name":"a.b","type":"predicate","instructions":"Red?"},{"name":"color","type":"choice","instructions":"Warm?","choices":[{"value":true,"description":"warm"},{"value":false,"description":"cool"}]},{"name":"rating","type":"score","instructions":"Rate","levels":[{"label":"No"},{"label":"Yes"}]}]}`), jevModel, withImages)
	if err != nil {
		t.Fatal(err)
	}
	if r.Questions["q0"]["type"] != "noul" || r.Questions["rating"]["criteria"].([]any)[1] != "Yes" || r.State.([]any)[0] != "Red" {
		t.Fatal(r)
	}
	out, err := r.Answers([]byte(`{"answers":{"color":{"type":"choice","choice":"true","probabilities":{"false":0.01,"true":0.99},"confidence":0.98},"q0":{"type":"noul","noul":0.99},"rating":{"type":"score","score":0.7,"confidence":0.4,"probabilities":{"0":0.3,"1":0.7}}},"usage":{"input_tokens":122,"output_tokens":20}}`))
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Answers []struct {
			Name          string
			Probability   float64
			Choice        bool
			Probabilities []struct {
				Value       any
				Probability float64
			}
		}
		Usage map[string]int
	}
	if err := json.Unmarshal(out, &response); err != nil {
		t.Fatal(err)
	}
	a := response.Answers
	if len(a) != 3 || a[0].Name != "a.b" || a[0].Probability != 0.99 || !a[1].Choice || a[1].Probabilities[1].Value != false || a[2].Probabilities[1].Probability != 0.7 || response.Usage["input_tokens"] != 122 {
		t.Fatal(string(out))
	}
	if _, err = r.Answers([]byte(`{"answers":{"q0":{"type":"noul","noul":1}}}`)); err == nil {
		t.Fatal("accepted missing answers")
	}
}

func TestNativeScreenshot(t *testing.T) {
	var shot bytes.Buffer
	if err := png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 1920, 200))); err != nil {
		t.Fatal(err)
	}
	frame, err := Frame([]byte(`{"model":"~typesafe/jev-latest","state":{"task":"select"},"images":["data:image/png;base64,`+base64.StdEncoding.EncodeToString(shot.Bytes())+`"],"questions":{"check.1":{"type":"noul","instructions":"OK?"}}}`), []string{jevModel})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Translate(frame, jevModel, withImages)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Translate(bytes.Replace(frame, []byte(`"noul"`), []byte(`"box"`), 1), jevModel, withImages); err == nil {
		t.Fatal("box coordinates would refer to padded pixels")
	}
	parts := r.State.([]any)
	if parts[0].(map[string]any)["task"] != "select" {
		t.Fatal("dropped user state")
	}
	url := parts[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, "data:image/png;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 1568 || cfg.Height != 280 {
		t.Fatal(cfg, err)
	}
	out, err := r.Answers([]byte(`{"answers":{"q0":{"type":"noul","noul":0.37}}}`))
	if err != nil || !bytes.Contains(out, []byte(`"check.1":{"noul":0.37,"type":"noul"}`)) {
		t.Fatal(string(out), err)
	}
}

func TestInvalidRequests(t *testing.T) {
	for _, bad := range []string{`{"model":"another","input":"test","questions":[{"type":"predicate","name":"q"}]}`, `{"model":"~typesafe/jev-latest","input":"test","questions":[{"type":"predicate","name":"q"},{"type":"predicate","name":"q"}]}`, `{"model":"~typesafe/jev-latest","input":[{"type":"input_image","image_url":"https://invalid.example/"}],"questions":[{"name":"q","type":"predicate"}]}`} {
		if _, err := Translate([]byte(bad), jevModel, withImages); err == nil {
			t.Fatal("accepted invalid request", bad)
		}
	}
}
