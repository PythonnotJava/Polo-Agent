// Package prefs 是偏好记忆：.agent/preferences.json（镜像到 prefs 表）。
// 语义见 §12.3：ask_policy=never / objection_policy=never / defaults / notes。
package prefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Prefs 是偏好记忆的内容（有界、可读、可手改）。
type Prefs struct {
	AskPolicy       string         `json:"ask_policy"`       // default | never
	ObjectionPolicy string         `json:"objection_policy"` // default | never
	Defaults        map[string]any `json:"defaults,omitempty"`
	Notes           []string       `json:"notes,omitempty"`
}

// Store 是偏好记忆的读写器。
type Store struct {
	Path string
	mu   sync.Mutex
	p    Prefs
	// OnChange 变更回调（用于镜像进 db）。
	OnChange func(Prefs)
}

// PrefEntry 是一条偏好条目（给 UI 的「条目」视图：一行一条，可删）。
type PrefEntry struct {
	// Key 是稳定标识，删除时回传它：ask_policy | objection_policy | defaults.<k> | note.<i>
	Key   string `json:"key"`
	Kind  string `json:"kind"` // policy | default | note
	Label string `json:"label"`
	Value string `json:"value"`
}

// KeyNames 是允许的固定键（未知键报错时提示用）。
var KeyNames = []string{"ask_policy", "objection_policy", "defaults.<名>", "note"}

// Entries 把偏好拍平成条目列表（设置页用：不再显示一坨 JSON）。
func (s *Store) Entries() []PrefEntry {
	p := s.Get()
	out := []PrefEntry{
		{Key: "ask_policy", Kind: "policy", Label: "反问策略", Value: p.AskPolicy},
		{Key: "objection_policy", Kind: "policy", Label: "反驳策略", Value: p.ObjectionPolicy},
	}
	ks := make([]string, 0, len(p.Defaults))
	for k := range p.Defaults {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		out = append(out, PrefEntry{
			Key: "defaults." + k, Kind: "default", Label: k, Value: fmtValue(p.Defaults[k]),
		})
	}
	for i, n := range p.Notes {
		out = append(out, PrefEntry{
			Key: fmt.Sprintf("note.%d", i), Kind: "note",
			Label: "备注 " + strconv.Itoa(i+1), Value: n,
		})
	}
	return out
}

// Delete 删掉一条偏好条目。
//   - ask_policy / objection_policy → 恢复成 default
//   - defaults.<k>                  → 删掉这个键
//   - note.<i>                      → 删掉这条备注（越界报错，不静默）
func (s *Store) Delete(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("pref_delete: key 为空")
	}
	s.mu.Lock()
	switch {
	case key == "ask_policy":
		s.p.AskPolicy = "default"
	case key == "objection_policy":
		s.p.ObjectionPolicy = "default"
	case strings.HasPrefix(key, "defaults."):
		k := strings.TrimPrefix(key, "defaults.")
		if _, ok := s.p.Defaults[k]; !ok {
			s.mu.Unlock()
			return fmt.Errorf("没有这条偏好: %s", key)
		}
		delete(s.p.Defaults, k)
	case strings.HasPrefix(key, "note."):
		i, err := strconv.Atoi(strings.TrimPrefix(key, "note."))
		if err != nil || i < 0 || i >= len(s.p.Notes) {
			s.mu.Unlock()
			return fmt.Errorf("没有这条备注: %s", key)
		}
		s.p.Notes = append(s.p.Notes[:i], s.p.Notes[i+1:]...)
	default:
		s.mu.Unlock()
		return fmt.Errorf("未知偏好键 %q；可用: %s", key, strings.Join(KeyNames, " | "))
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return err
	}
	if s.OnChange != nil {
		s.OnChange(snap)
	}
	return nil
}

// fmtValue 把任意值渲染成一行文字（UI 显示 + 提示词里也用它）。
func fmtValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// Default 返回默认偏好。
func Default() Prefs {
	return Prefs{
		AskPolicy:       "default",
		ObjectionPolicy: "default",
		Defaults:        map[string]any{"language": "zh-CN", "output_format": "markdown"},
		Notes:           []string{},
	}
}

// Load 从路径读偏好（不存在则返回默认）。
func Load(path string) (*Store, error) {
	s := &Store{Path: path, p: Default()}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	var p Prefs
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.AskPolicy == "" {
		p.AskPolicy = "default"
	}
	if p.ObjectionPolicy == "" {
		p.ObjectionPolicy = "default"
	}
	if p.Defaults == nil {
		p.Defaults = map[string]any{}
	}
	s.p = p
	return s, nil
}

// Get 返回当前偏好的副本。
func (s *Store) Get() Prefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.p
	p.Defaults = map[string]any{}
	for k, v := range s.p.Defaults {
		p.Defaults[k] = v
	}
	p.Notes = append([]string{}, s.p.Notes...)
	return p
}

// Set 写一条偏好（key 可以是 "ask_policy" / "objection_policy" / "defaults.language" / "notes"）。
func (s *Store) Set(key string, value any) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("pref_set: key 为空")
	}
	s.mu.Lock()
	switch key {
	case "ask_policy":
		v, ok := value.(string)
		if !ok || (v != "default" && v != "never") {
			s.mu.Unlock()
			return errors.New("ask_policy 只能是 default 或 never")
		}
		s.p.AskPolicy = v
	case "objection_policy":
		v, ok := value.(string)
		if !ok || (v != "default" && v != "never") {
			s.mu.Unlock()
			return errors.New("objection_policy 只能是 default 或 never")
		}
		s.p.ObjectionPolicy = v
	case "notes", "note":
		switch v := value.(type) {
		case string:
			v = strings.TrimSpace(v)
			if v == "" {
				s.mu.Unlock()
				return errors.New("note 不能是空字符串")
			}
			s.p.Notes = append(s.p.Notes, v)
		case []any:
			out := []string{}
			for _, x := range v {
				if str, ok := x.(string); ok && strings.TrimSpace(str) != "" {
					out = append(out, str)
				}
			}
			s.p.Notes = out
		default:
			s.mu.Unlock()
			return errors.New("notes 需要 string 或 []string")
		}
	case "defaults":
		// 整个 defaults 一次写掉（APP / 手改场景）
		m, ok := value.(map[string]any)
		if !ok {
			s.mu.Unlock()
			return errors.New("defaults 需要对象（map）")
		}
		s.p.Defaults = m
	default:
		if strings.HasPrefix(key, "defaults.") {
			k := strings.TrimPrefix(key, "defaults.")
			if strings.TrimSpace(k) == "" {
				s.mu.Unlock()
				return errors.New("defaults. 后面要有名字")
			}
			if s.p.Defaults == nil {
				s.p.Defaults = map[string]any{}
			}
			s.p.Defaults[k] = value
		} else {
			// 未知 key：以前会静默塞进 defaults（对行为零影响、极难排查）。现在报错 + 给出可用键。
			s.mu.Unlock()
			return fmt.Errorf("未知偏好键 %q；可用: %s", key, strings.Join(KeyNames, " | "))
		}
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return err
	}
	if s.OnChange != nil {
		s.OnChange(snap)
	}
	return nil
}

func (s *Store) snapshotLocked() Prefs {
	p := s.p
	p.Defaults = map[string]any{}
	for k, v := range s.p.Defaults {
		p.Defaults[k] = v
	}
	p.Notes = append([]string{}, s.p.Notes...)
	return p
}

func (s *Store) save() error {
	s.mu.Lock()
	b, err := json.MarshalIndent(s.p, "", "  ")
	path := s.Path
	s.mu.Unlock()
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Clear 清空偏好（设置页「清空」用）。
func (s *Store) Clear() error {
	s.mu.Lock()
	s.p = Default()
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return err
	}
	if s.OnChange != nil {
		s.OnChange(snap)
	}
	return nil
}

// PromptSection 生成系统提示里的 PREFERENCES 段。
func (s *Store) PromptSection() string {
	p := s.Get()
	var sb strings.Builder
	sb.WriteString("## PREFERENCES（用户偏好记忆）\n")
	sb.WriteString("- ask_policy: " + p.AskPolicy + "\n")
	sb.WriteString("- objection_policy: " + p.ObjectionPolicy + "\n")
	if len(p.Defaults) > 0 {
		ks := make([]string, 0, len(p.Defaults))
		for k := range p.Defaults {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			sb.WriteString("- " + k + ": " + fmtValue(p.Defaults[k]) + "\n")
		}
	}
	for i, n := range p.Notes {
		sb.WriteString("- note(" + strconv.Itoa(i+1) + "): " + n + "\n")
	}
	sb.WriteString("说明：ask_policy=never 时不要弹阻塞反问（改用带默认假设直接做，并在回复开头写明假设）；objection_policy=never 时不要弹阻塞反驳卡（只在回复里写一句提醒）。\n")
	return sb.String()
}

// AskNever 判断是否应该降级阻塞反问。
func (s *Store) AskNever() bool { return s.Get().AskPolicy == "never" }

// ObjectionNever 判断是否应该降级阻塞反驳。
func (s *Store) ObjectionNever() bool { return s.Get().ObjectionPolicy == "never" }
