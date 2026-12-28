package decisions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"reflect"
	"strings"
	"testing"
)

func TestAdapterAndExecutorModelBoundaries(t *testing.T) {
	raw := []byte(`{"model":"morph/prism","state":"Sample","provider":{"only":["x"]},"models":["other"],"api_key":"ignored","questions":{"is_ai":{"type":"noul","instructions":"This text was written by an AI model."}}}`)
	for _, allowed := range [][]string{nil, {}, {"morph/*"}, {"morph/prism:free"}, {"Morph/prism"}} {
		if _, err := Frame(raw, allowed); err == nil {
			t.Fatalf("allowed a model outside %q", allowed)
		}
	}
	frame, err := Frame(raw, []string{jevModel, "morph/prism"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(frame, []byte("provider")) || bytes.Contains(frame, []byte("api_key")) {
		t.Fatal("framed client overrides")
	}
	if _, err := Translate(frame, "morph/prism:free", nil); err == nil {
		t.Fatal("accepted mismatched payload model")
	}
	r, err := Translate(frame, "morph/prism", []string{"text"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err = json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got["provider"], map[string]any{"allow_fallbacks": false}) || len(got) != 4 || r.Questions["is_ai"]["instructions"] != "This text was written by an AI model." {
		t.Fatal(string(body))
	}
	direct := `{"model":"morph/prism","input":"sample","questions":[{"type":"predicate","name":"is_ai"}],"provider":{"only":["test"],"allow_fallbacks":true},"models":["another"],"url":"https://invalid.example"}`
	r, err = Translate([]byte(direct), "morph/prism", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err = json.Marshal(r)
	if err != nil || bytes.Contains(body, []byte("test")) || bytes.Contains(body, []byte("another")) || bytes.Contains(body, []byte("invalid.example")) || !bytes.Contains(body, []byte(`"allow_fallbacks":false`)) {
		t.Fatal(string(body), err)
	}
	for _, invalid := range []string{direct + `{}`, strings.Replace(direct, `"questions":`, `"stream":true,"questions":`, 1)} {
		if _, err = Translate([]byte(invalid), "morph/prism", nil); err == nil {
			t.Fatal("accepted streaming or trailing input")
		}
	}
}

func TestNativeFieldsAndNameCollision(t *testing.T) {
	const model = "liquid/d1.3"
	raw := []byte(`{"model":"liquid/d1.3","state":{"prompt":"ticket"},"questions":{"a.b":{"type":"predicate","instructions":["Is it",{"kind":"urgent"}],"criteria":{"true":"rush","false":"routine"},"metadata":{"field":1}},"q0":{"type":"extract_number","criteria":{"integer":true}}}}`)
	frame, err := Frame(raw, []string{model})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Translate(frame, model, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Questions["q0"]["type"] != "extract_number" || r.Questions["q1"]["metadata"] == nil || r.Questions["q1"]["criteria"] == nil {
		t.Fatal(r.Questions)
	}
	out, err := r.Answers([]byte(`{"answers":{"q1":{"type":"noul","noul":0.71},"q0":{"type":"extract_number","value":275}}}`))
	if err != nil || !bytes.Contains(out, []byte(`"a.b":{"noul":0.71,"type":"noul"}`)) || !bytes.Contains(out, []byte(`"q0":{"type":"extract_number","value":275}`)) {
		t.Fatal(string(out), err)
	}
}

func TestRavenTrajectoryAndEvidence(t *testing.T) {
	const model = "langchain/raven-1:free"
	const state = `{"system":"analyze","messages":[{"role":"human","content":"Confirm"},{"role":"ai","content":[{"type":"tool_call","id":"call","name":"confirm","args":{"order":9007199254740993}}]},{"role":"tool","tool_call_id":"call","content":"confirmed"}]}`
	r, err := Translate([]byte(`{"model":"langchain/raven-1:free","input":`+state+`,"questions":[{"type":"predicate","name":"done"},{"type":"choice","name":"which","choices":[{"value":true},{"value":false}]},{"type":"score","name":"level","levels":[{"label":"No"},{"label":"Yes"}]},{"type":"predicate","name":"safe"}],"provider":{"allow_fallbacks":true},"stream":false}`), model, []string{"text"})
	if err != nil {
		t.Fatal(err)
	}
	var expected any
	if !decode([]byte(state), &expected) || !reflect.DeepEqual(r.State, expected) {
		t.Fatalf("changed trajectory: %#v", r.State)
	}
	const evidence = `[{"text":"confirmed","score":0.7,"start":15,"end":24,"sources":[{"message":2,"path":["content"],"start":0,"end":9}],"native_sources":[{"message":2,"block":null,"start":0,"end":9}]}]`
	out, err := r.Answers([]byte(`{"answers":{"which":{"type":"choice","choice":"false"},"safe":{"type":"refusal"},"done":{"type":"noul","noul":0.97,"evidence":` + evidence + `},"level":{"type":"score","score":0.5,"legend":{"0":"No","1":"Yes"}}},"usage":{"input_tokens":35,"output_tokens":2,"cost":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Answers []map[string]any
		Usage   map[string]any
	}
	if !decode(out, &got) || !decode([]byte(evidence), &expected) || len(got.Answers) != 4 {
		t.Fatal(string(out))
	}
	a := got.Answers
	if !reflect.DeepEqual(a[0]["evidence"], expected) || a[0]["probability"] != json.Number("0.97") || a[1]["choice"] != false || a[2]["legend"] == nil || a[3]["type"] != "refusal" || a[3]["name"] != "safe" || got.Usage["cost"] != json.Number("0") {
		t.Fatal(string(out))
	}
	if _, exists := a[1]["probabilities"]; exists {
		t.Fatal("invented probabilities")
	}
}

func TestNativeRavenToolCallPaths(t *testing.T) {
	const model = "langchain/raven-1"
	const state = `{"instructions":"lookup","input":[{"type":"function_call","call_id":"id","name":"look","arguments":"{\"a\": 1}"},{"type":"function_call_output","call_id":"id","output":"found"}]}`
	frame, err := Frame([]byte(`{"model":"langchain/raven-1","state":`+state+`,"questions":{"outcome":{"type":"choice","criteria":{"done":"completed","not_done":"incomplete"}}}}`), []string{model})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Translate(frame, model, []string{"text"})
	var expected any
	if err != nil || !decode([]byte(state), &expected) || !reflect.DeepEqual(r.State, expected) {
		t.Fatal("changed native trajectory", err)
	}
	const response = `{"answers":{"outcome":{"type":"choice","choice":"done","evidence":[{"text":"found","score":0.6,"sources":[{"path":["input",1,"output"],"start":0,"end":5}]}]}}}`
	out, err := r.Answers([]byte(response))
	var actual any
	if err != nil || !decode([]byte(response), &expected) || !decode(out, &actual) || !reflect.DeepEqual(actual, expected) {
		t.Fatal("changed native evidence", string(out), err)
	}
}

func TestRavenValidation(t *testing.T) {
	for _, model := range []string{"langchain/raven-1", "langchain/raven-1:free"} {
		for _, state := range []string{`"plain text"`, `[]`, `["plain text"]`, `[{"type":"input_text","text":"hi"}]`, `{"other":[]}`, `{"input":""}`, `{"steps":[{}]}`, `{"messages":[{"role":"tool","content":[{"type":"tool_result","content":[{"type":"image","source":{}}]}]}]}`, `[{"role":"user","content":{"assets":{"hidden":{}}}}]`} {
			body := fmt.Sprintf(`{"model":%q,"input":%s,"questions":[{"name":"done","type":"predicate"}]}`, model, state)
			if _, err := Translate([]byte(body), model, withImages); err == nil {
				t.Fatalf("accepted invalid Raven state %s", state)
			}
		}
		for _, state := range []string{`{"input":"text"}`, `[{"role":"ai","content":[{"type":"tool_call","args":{"images":["filename.png"]}}]}]`, `[{"role":"user","content":"run"}]`, `{"input":[{"type":"function_call_output","call_id":"id","output":"ok"}]}`, `{"steps":[{"source":"agent","message":"run","observation":{"results":[{"content":"ok"}]}}]}`} {
			body := fmt.Sprintf(`{"model":%q,"input":%s,"questions":[{"name":"done","type":"predicate"}]}`, model, state)
			r, err := Translate([]byte(body), model, nil)
			var expected any
			if err != nil || !decode([]byte(state), &expected) || !reflect.DeepEqual(r.State, expected) {
				t.Fatalf("lost trajectory %s: %v", state, err)
			}
		}
	}
}

func TestRavenQuestionAndMediaLimits(t *testing.T) {
	const model = "langchain/raven-1"
	const prefix = `{"model":"langchain/raven-1","input":[{"role":"user","content":"hi"}],`
	choices := make([]string, 17)
	for i := range choices {
		choices[i] = fmt.Sprintf(`{"value":%d}`, i)
	}
	if _, err := Translate([]byte(prefix+`"questions":[{"name":"c","type":"choice","choices":[`+strings.Join(choices[:16], ",")+`]}]}`), model, nil); err != nil {
		t.Fatal("rejected 16 choices", err)
	}
	for _, fields := range []string{
		`"assets":{},"questions":[{"name":"done","type":"predicate"}]`,
		`"images":["data:image/png;base64,AAAA"],"questions":[{"name":"done","type":"predicate"}]`,
		`"questions":[{"name":"c","type":"choice","choices":[` + strings.Join(choices, ",") + `]}]`,
		`"questions":[{"name":"s","type":"score","levels":[` + strings.Repeat(`{"label":"a"},`, 16) + `{"label":"b"}]}]`,
		`"systemone":true,"questions":[{"name":"bad","question":{"type":"choice","criteria":{"only":"x"}}}]`,
		`"systemone":true,"questions":[{"name":"bad","question":{"type":"score","criteria":["only"]}}]`,
		`"systemone":true,"questions":[{"name":"bad","question":{"type":"box","instructions":"find"}}]`,
		`"systemone":true,"questions":[{"name":"bad","question":{"type":"noul","instructions":[{"type":"input_image","image_url":"inline"}]}}]`,
	} {
		if _, err := Translate([]byte(prefix+fields+`}`), model, withImages); err == nil {
			t.Fatalf("accepted %s", fields)
		}
	}
	questions := make([]string, 11)
	for i := range questions {
		questions[i] = fmt.Sprintf(`{"name":"q%d","type":"predicate"}`, i)
	}
	for _, count := range []int{10, 11} {
		_, err := Translate([]byte(prefix+`"questions":[`+strings.Join(questions[:count], ",")+`]}`), model, nil)
		if (err == nil) != (count == 10) {
			t.Fatalf("unexpected result with %d questions: %v", count, err)
		}
	}
}

func TestScoreRubricAndStructuredJevInput(t *testing.T) {
	const state = `[{"title":"ticket","content":"request"},{"role":"assistant","content":null,"tool_calls":[{"id":"call","function":{"name":"test","arguments":"{}"}}]},{"type":"function_call_output","output":"passed"},{"role":"user","content":[{"type":"input_json","json":{"ok":true}}]}]`
	r, err := Translate([]byte(`{"model":"~typesafe/jev-latest","input":`+state+`,"questions":[{"name":"quality","type":"score","levels":[{"label":"No"},{"label":"Yes","description":"All tests passed"}]}]}`), jevModel, withImages)
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if !decode([]byte(state), &want) || !reflect.DeepEqual(r.State, want) || r.Questions["quality"]["criteria"].([]any)[1] != "Yes: All tests passed" {
		t.Fatal("lost input or rubric", r)
	}
	out, err := r.Answers([]byte(`{"answers":{"quality":{"type":"score","score":0.9,"probabilities":{"0":0.1,"1":0.9}}}}`))
	if err != nil || !bytes.Contains(out, []byte(`"label":"Yes","probability":0.9,"value":1`)) {
		t.Fatal("lost original label", string(out), err)
	}
}

func TestRejectMismatchedAnswers(t *testing.T) {
	r, err := Translate([]byte(`{"model":"m","input":"test","questions":[{"type":"choice","name":"color","choices":[{"value":"red"},{"value":"blue"}]}]}`), "m", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, answer := range []string{
		`{"type":"noul","noul":0.7}`,
		`{"type":"choice","choice":"green"}`,
		`{"type":"choice","choice":"red","probabilities":{"red":0.8}}`,
		`{"type":"choice","choice":"red","probabilities":{"red":0.8,"green":0.2}}`,
		`{"type":"choice","choice":"red","probabilities":{"red":1.1,"blue":-0.1}}`,
	} {
		if _, err = r.Answers([]byte(`{"answers":{"color":` + answer + `}}`)); err == nil {
			t.Fatalf("accepted %s", answer)
		}
	}
}

func TestGenericMediaAndAssetCapability(t *testing.T) {
	const model = "cloudflare/clef-omni"
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 12, 9))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(img.Bytes())
	prompt := `{"model":"cloudflare/clef-omni","input":[{"type":"input_image","image_url":"data:image/png;base64,` + encoded + `"}],"questions":[{"type":"choice","name":"media","choices":[{"value":"images"},{"value":"video"}]}]}`
	r, err := Translate([]byte(prompt), model, withImages)
	if err != nil {
		t.Fatal(err)
	}
	part := r.State.([]any)[0].(map[string]any)
	if part["type"] != "image_url" || part["image_url"].(map[string]any)["url"] != "data:image/png;base64,"+encoded {
		t.Fatal("lost inline input image")
	}
	for _, invalid := range []string{"https://example.invalid/shot", "data:image/png;base64,AAAA", "data:image/jpeg;base64," + encoded} {
		bad := strings.Replace(prompt, "data:image/png;base64,"+encoded, invalid, 1)
		if _, err = Translate([]byte(bad), model, withImages); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	asset := `"assets":{"frame":{"type":"image","format":"png","data_base64":"` + encoded + `"}}`
	for _, native := range []bool{false, true} {
		body := []byte(`{"model":"cloudflare/clef-omni","input":["frame"],` + asset + `,"questions":[{"name":"yes","type":"predicate"}]}`)
		if native {
			var err error
			body, err = Frame([]byte(`{"model":"cloudflare/clef-omni","state":["frame"],`+asset+`,"questions":{"yes":{"type":"noul"}}}`), []string{model})
			if err != nil {
				t.Fatal(err)
			}
		}
		r, err := Translate(body, model, withImages)
		if err != nil || r.Assets["frame"]["data_base64"] != encoded {
			t.Fatal("lost or resized a generic asset", err)
		}
		if _, err = Translate(body, model, []string{"text"}); err == nil {
			t.Fatal("text-only model accepted assets")
		}
	}
	for _, tc := range []struct{ modality, part string }{
		{"image", `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + encoded + `"}}`},
		{"audio", `{"type":"input_audio","input_audio":{"format":"mp3","data":"SUQz"}}`},
		{"video", `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA"}}`},
		{"file", `{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg=="}}`},
	} {
		state := `[{"role":"assistant","content":"done","tool_calls":[{"id":"call"}]},` + tc.part + `]`
		body := []byte(`{"model":"cloudflare/clef-omni","input":` + state + `,"questions":[{"name":"check","type":"predicate"}]}`)
		if _, err := Translate(body, model, []string{"text"}); err == nil {
			t.Fatalf("accepted %s without capability", tc.modality)
		}
		r, err := Translate(body, model, []string{"text", tc.modality})
		var expected any
		if err != nil || !decode([]byte(state), &expected) || !reflect.DeepEqual(r.State, expected) {
			t.Fatalf("changed %s input: %v", tc.modality, err)
		}
	}
}
