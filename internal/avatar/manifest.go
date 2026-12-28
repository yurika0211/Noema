package avatar

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const modelPath = "live2d/hiori.model3.json"

type manifest struct {
	Schema         string                          `json:"schema_version"`
	ID             string                          `json:"id"`
	Version        string                          `json:"version"`
	DisplayName    string                          `json:"display_name"`
	License        string                          `json:"license"`
	Attribution    string                          `json:"attribution"`
	LocalUse       bool                            `json:"local_use_allowed"`
	Redistribution *bool                           `json:"redistribution_allowed"`
	Live2D         struct{ Model, Runtime string } `json:"live2d"`
	Stills         struct{ Bust, Theater string }  `json:"stills"`
	Backgrounds    struct{ Library string }        `json:"backgrounds"`
	Expressions    []string                        `json:"expression_ids"`
	Motions        []string                        `json:"motion_ids"`
	Files          []struct{ Path, SHA256 string } `json:"files"`
}

var (
	version     = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	credit      = regexp.MustCompile(`^[\pL\pN\pM ©· _.,，、（）()&+-]{1,128}$`)
	identifier  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	texture     = regexp.MustCompile(`^textures/[A-Za-z0-9_-]{1,80}\.(png|webp)$`)
	expressions = []string{"neutral", "thinking", "focused", "smile", "shy", "puzzled"}
	motions     = []string{"idle_breath", "idle_blink"}
)

func exactIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, id := range want {
		if !slices.Contains(got, id) {
			return false
		}
	}
	return true
}

func (m *manifest) valid() bool {
	return m.Schema == "noema.character-assets.v1" && m.ID == "hiori" && m.DisplayName == "灯織" &&
		version.MatchString(m.Version) && credit.MatchString(m.Attribution) && strings.TrimSpace(m.Attribution) != "" &&
		(m.License == "LICENSE.txt" || m.License == "见 LICENSE.txt") && m.LocalUse && m.Redistribution != nil &&
		m.Live2D.Model == modelPath && (m.Live2D.Runtime == "cubism4" || m.Live2D.Runtime == "cubism5") &&
		(m.Stills.Bust == "still/hiori-bust.png" || m.Stills.Bust == "still/hiori-bust.webp") &&
		(m.Stills.Theater == "still/hiori-theater.png" || m.Stills.Theater == "still/hiori-theater.webp") &&
		(m.Backgrounds.Library == "" || m.Backgrounds.Library == "bg/library.jpg" || m.Backgrounds.Library == "bg/library.webp") &&
		exactIDs(m.Expressions, expressions) && exactIDs(m.Motions, motions) && len(m.Files) <= 64
}

// Only the descriptor controls dependencies. Never interpret motion, expression,
// texture or moc bytes. Sound, user data and extensions are outside this profile.
type model3 struct {
	Version        int
	FileReferences struct {
		Moc, Physics, DisplayInfo string
		Textures                  []string
		Expressions               []struct{ Name, File string }
		Motions                   map[string][]struct {
			File                    string
			FadeInTime, FadeOutTime float64
		}
	}
	Groups []struct {
		Target, Name string
		Ids          []string
	}
	HitAreas []struct{ Id, Name string }
}

// Build the inventory from the allowlist, never by opening paths supplied
// directly by manifest.files. Cubism references are relative to live2d/.
func (model *model3) requiredFiles(m *manifest) ([]string, error) {
	invalid := errors.New("unsupported model version, IDs or resource references")
	ref := model.FileReferences
	if model.Version != 3 || ref.Moc != "hiori.moc3" || len(ref.Textures) == 0 ||
		(ref.Physics != "" && ref.Physics != "hiori.physics3.json") ||
		(ref.DisplayInfo != "" && ref.DisplayInfo != "hiori.cdi3.json") {
		return nil, invalid
	}
	names := []string{"LICENSE.txt", m.Stills.Bust, m.Stills.Theater, "live2d/hiori.moc3"}
	if m.Backgrounds.Library != "" {
		names = append(names, m.Backgrounds.Library)
	}
	for _, path := range []string{ref.Physics, ref.DisplayInfo} {
		if path != "" {
			names = append(names, "live2d/"+path)
		}
	}
	for _, path := range ref.Textures {
		if !texture.MatchString(path) {
			return nil, invalid
		}
		names = append(names, "live2d/"+path)
	}
	var ids []string
	for _, exp := range ref.Expressions {
		if exp.File != "expressions/"+exp.Name+".exp3.json" {
			return nil, invalid
		}
		ids = append(ids, exp.Name)
		names = append(names, "live2d/"+exp.File)
	}
	if !exactIDs(ids, expressions) {
		return nil, invalid
	}
	ids = nil
	for group, entries := range ref.Motions {
		if (group != "Idle" && !slices.Contains(motions, group)) || len(entries) == 0 {
			return nil, invalid
		}
		for _, motion := range entries {
			id := strings.TrimSuffix(strings.TrimPrefix(motion.File, "motions/"), ".motion3.json")
			if !slices.Contains(motions, id) || motion.File != "motions/"+id+".motion3.json" ||
				(group != "Idle" && id != group) {
				return nil, invalid
			}
			ids = append(ids, id)
			names = append(names, "live2d/"+motion.File)
		}
	}
	for _, area := range model.HitAreas {
		if !identifier.MatchString(area.Id) || !credit.MatchString(area.Name) {
			return nil, invalid
		}
	}
	// Cubism exports may implement blinking as an eye parameter group.
	for _, g := range model.Groups {
		if g.Target != "Parameter" || (g.Name != "EyeBlink" && g.Name != "LipSync") {
			return nil, invalid
		}
		for _, id := range g.Ids {
			if !identifier.MatchString(id) {
				return nil, invalid
			}
		}
		if g.Name == "EyeBlink" && len(g.Ids) > 0 && !slices.Contains(ids, "idle_blink") {
			ids = append(ids, "idle_blink")
		}
	}
	if !exactIDs(ids, motions) {
		return nil, invalid
	}
	return names, nil
}

// encoding/json accepts repeated fields (including different casing). Reject
// ambiguous descriptors before interpreting them on different clients.
func strictJSON(raw []byte, dst any) bool {
	if !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	return uniqueKeys(d)
}

func uniqueKeys(d *json.Decoder) bool {
	tok, err := d.Token()
	if err != nil {
		return false
	}
	kind, container := tok.(json.Delim)
	if !container {
		return true
	}
	seen := make(map[string]bool)
	for d.More() {
		if kind == '{' {
			key, err := d.Token()
			if err != nil {
				return false
			}
			name := strings.ToLower(key.(string))
			if seen[name] {
				return false
			}
			seen[name] = true
		}
		if !uniqueKeys(d) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}
