package decisions

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"slices"
	"strings"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

func decisionState(input any) (any, error) {
	messages, ok := input.([]any)
	if !ok {
		return input, nil
	}
	var state []any
	for _, msg := range messages {
		m, _ := msg.(map[string]any)
		content, exists := m["content"]
		if !exists {
			state = append(state, simplePart(msg))
			continue
		}
		// Flatten only plain messages. Tool calls, extra fields and unknown
		// content blocks must remain intact for the model to inspect.
		if !simpleMessage(m) {
			state = append(state, msg)
			continue
		}
		if len(messages) > 1 && m["role"] != nil {
			state = append(state, map[string]any{"role": m["role"]})
		}
		if parts, ok := content.([]any); ok {
			for _, part := range parts {
				state = append(state, simplePart(part))
			}
		} else {
			state = append(state, content)
		}
	}
	if len(state) == 0 {
		return nil, errors.New("empty decision input")
	}
	return state, nil
}

func simplePart(part any) any {
	p, _ := part.(map[string]any)
	if text, ok := p["text"].(string); ok && len(p) == 2 && (p["type"] == "input_text" || p["type"] == "text" || p["type"] == "output_text") {
		return text
	}
	return part
}

func simpleMessage(m map[string]any) bool {
	for k := range m {
		if k != "role" && k != "content" && k != "type" {
			return false
		}
	}
	if m["role"] == nil || m["type"] != nil && m["type"] != "message" {
		return false
	}
	switch content := m["content"].(type) {
	case string:
		return true
	case []any:
		for _, part := range content {
			if _, ok := simplePart(part).(string); ok {
				continue
			}
			p, _ := part.(map[string]any)
			if p["type"] != "input_image" && p["type"] != "image_url" {
				return false
			}
		}
		return len(content) > 0
	}
	return false
}

type mediaPolicy struct {
	modalities []string
	resize     bool
	noPadding  bool
	openAI     bool
	maxBytes   int
}

var (
	errMedia = errors.New("unsupported or malformed Decisions media; only inline data is allowed")
	errImage = errors.New("expected a supported inline image")
)

// Criteria keys are option labels, not media fields (for example a choice
// between "images" and "video"). Inspect the guidance at each label instead.
func (p mediaPolicy) question(q map[string]any) error {
	for key, value := range q {
		if key == "criteria" {
			if options, ok := value.(map[string]any); ok {
				for _, guidance := range options {
					if err := p.check(guidance, 0); err != nil {
						return err
					}
				}
				continue
			}
		}
		if key == "assets" || key == "images" {
			return errMedia
		}
		if err := p.check(value, 0); err != nil {
			return err
		}
	}
	return nil
}

// Check the full tree, not just the first message: trajectories can contain
// arbitrarily nested content blocks, tool results and structured guidance.
func (p mediaPolicy) check(value any, depth int) error {
	switch v := value.(type) {
	case []any:
		if depth >= 64 {
			return errors.New("Decisions content exceeds 64 levels of nesting")
		}
		for _, child := range v {
			if err := p.check(child, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		if depth >= 64 {
			return errors.New("Decisions content exceeds 64 levels of nesting")
		}
		kind, _ := v["type"].(string)
		switch kind {
		case "input_image", "image_url":
			return p.imagePart(v)
		case "input_audio", "video_url", "file":
			return p.inlinePart(kind, v)
		case "image", "audio", "video", "input_video", "input_file", "document", "asset":
			return errMedia
		}
		for key, child := range v {
			// Tool arguments are opaque data, not multimodal content blocks.
			if (kind == "tool_call" || kind == "invalid_tool_call") && key == "args" ||
				kind == "tool_use" && key == "input" || key == "arguments" && (kind == "function_call" || v["function_name"] != nil || v["name"] != nil) {
				continue
			}
			switch key {
			case "assets", "images", "image_url", "input_image", "input_audio", "video_url", "file_data", "image_base64", "data_base64":
				return errMedia
			case "image", "asset", "audio", "video":
				switch content := child.(type) {
				case []any, map[string]any:
					return errMedia
				case string:
					if strings.HasPrefix(content, "https://") || strings.HasPrefix(content, "http://") {
						return errMedia
					}
				}
			}
			if err := p.check(child, depth+1); err != nil {
				return err
			}
		}
	case string:
		// A data URL outside a recognized media part is not a Decisions
		// image, audio, video or file. Do not silently send one as text.
		if strings.HasPrefix(v, "data:") && strings.Contains(v, ";base64,") {
			return errMedia
		}
	}
	return nil
}

func (p mediaPolicy) assets(assets map[string]map[string]any) error {
	if assets != nil && !slices.Contains(p.modalities, "image") {
		return errors.New("this Decisions model does not accept image assets")
	}
	for key, asset := range assets {
		format, _ := asset["format"].(string)
		data, _ := asset["data_base64"].(string)
		kind, typed := asset["type"]
		if strings.TrimSpace(key) == "" || (typed && (kind != "image" || len(asset) != 3)) || (!typed && len(asset) != 2) {
			return errors.New("invalid Decisions image asset")
		}
		if format == "jpg" {
			format = "jpeg"
		}
		if format != "png" && format != "jpeg" {
			return errImage
		}
		resized, err := p.checkedImage(format, data)
		if err != nil {
			return err
		}
		if resized != "" {
			asset["format"], asset["data_base64"] = "png", resized
		}
	}
	return nil
}

func (p mediaPolicy) imagePart(part map[string]any) error {
	if !slices.Contains(p.modalities, "image") {
		return errors.New("this Decisions model does not accept images")
	}
	imageURL, ok := part["image_url"].(map[string]any)
	if !ok {
		imageURL = map[string]any{"url": part["image_url"]}
	}
	url, _ := imageURL["url"].(string)
	prefix, data, ok := strings.Cut(url, ";base64,")
	if !ok || !strings.HasPrefix(prefix, "data:image/") {
		return errImage
	}
	format := strings.TrimPrefix(prefix, "data:image/")
	if format != "png" && format != "jpeg" && (p.resize || format != "webp") {
		return errImage
	}
	resized, err := p.checkedImage(format, data)
	if err != nil {
		return err
	}
	if resized != "" {
		imageURL["url"] = "data:image/png;base64," + resized
	}
	if detail, ok := part["detail"]; ok {
		imageURL["detail"] = detail
		delete(part, "detail")
	}
	if detail, ok := imageURL["detail"]; ok && detail != "auto" && detail != "low" && detail != "high" {
		return errImage
	}
	if len(part) != 2 || len(imageURL) > 1 && (len(imageURL) != 2 || imageURL["detail"] == nil) {
		return errImage
	}
	if p.openAI {
		part["type"], part["image_url"] = "input_image", url
		if detail, ok := imageURL["detail"]; ok {
			part["detail"] = detail
		}
		return nil
	}
	part["type"], part["image_url"] = "image_url", imageURL
	return nil
}

func (p mediaPolicy) inlinePart(kind string, part map[string]any) error {
	payload, _ := part[kind].(map[string]any)
	if len(part) != 2 || len(payload) == 0 {
		return errMedia
	}
	var data string
	switch kind {
	case "input_audio":
		if !slices.Contains(p.modalities, "audio") || len(payload) != 2 {
			return errMedia
		}
		switch payload["format"] {
		case "wav", "mp3", "mpeg", "m4a", "mp4", "aac", "aiff", "aif", "flac", "ogg", "opus", "webm":
		default:
			return errMedia
		}
		data, _ = payload["data"].(string)
	case "video_url":
		url, _ := payload["url"].(string)
		if !slices.Contains(p.modalities, "video") || len(payload) != 1 || !strings.HasPrefix(url, "data:video/") {
			return errMedia
		}
		_, data, _ = strings.Cut(url, ";base64,")
	case "file":
		url, _ := payload["file_data"].(string)
		_, filename := payload["filename"].(string)
		if !slices.Contains(p.modalities, "file") || len(payload) > 1 && (len(payload) != 2 || !filename) || !(strings.HasPrefix(url, "data:application/") || strings.HasPrefix(url, "data:text/csv;")) {
			return errMedia
		}
		_, data, _ = strings.Cut(url, ";base64,")
	}
	if data == "" || strings.ContainsAny(data, "\r\n") {
		return errMedia
	}
	decoder := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data))
	if _, err := io.Copy(io.Discard, decoder); err != nil {
		return errMedia
	}
	return nil
}

// Return a replacement PNG only when a Jev screenshot needs fitting. Avoid
// re-encoding (and changing the content of) valid inputs from other models.
func (p mediaPolicy) checkedImage(format, content string) (string, error) {
	if strings.ContainsAny(content, "\r\n") {
		return "", errImage
	}
	data, err := base64.StdEncoding.Strict().DecodeString(content)
	if err != nil || p.maxBytes > 0 && len(data) > p.maxBytes {
		return "", errImage
	}
	cfg, actual, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || actual != format || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 24000000/cfg.Height {
		return "", errImage
	}
	// DeskDive sends screen-sized PNGs. Fit larger frames without cropping
	// and pad very narrow images to Jev's minimum.
	const low, high = 280, 1568
	if !p.resize || cfg.Width >= low && cfg.Height >= low && cfg.Width <= high && cfg.Height <= high && len(data) <= 16<<20 {
		return "", nil
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", errImage
	}
	scale := min(1.0, float64(high)/float64(max(cfg.Width, cfg.Height)))
	w, h := max(1, int(math.Round(float64(cfg.Width)*scale))), max(1, int(math.Round(float64(cfg.Height)*scale)))
	if p.noPadding && (w < low || h < low) {
		return "", errors.New("Jev box questions require images that fit without padding")
	}
	dst := image.NewRGBA(image.Rect(0, 0, max(low, w), max(low, h)))
	offset := image.Pt((dst.Rect.Dx()-w)/2, (dst.Rect.Dy()-h)/2)
	if !offset.Eq(image.Point{}) {
		draw.Draw(dst, dst.Bounds(), image.NewUniform(src.At(0, 0)), image.Point{}, draw.Src)
	}
	xdraw.ApproxBiLinear.Scale(dst, image.Rect(0, 0, w, h).Add(offset), src, src.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
