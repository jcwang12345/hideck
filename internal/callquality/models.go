package callquality

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
)

const (
	Queued     = "queued"
	Processing = "processing"
	Ready      = "ready"
	Failed     = "failed"

	PlatformRuleScope = "platform"
)

type Job struct {
	CallID             string    `gorm:"primaryKey" json:"call_id"`
	EnterpriseID       string    `gorm:"index" json:"-"`
	Status             string    `gorm:"index" json:"status"`
	Attempts           int       `json:"-"`
	RunToken           string    `json:"-"`
	TerminalWorkerID   string    `gorm:"not null;default:'';index" json:"-"`
	NextRun            time.Time `gorm:"index" json:"-"`
	RemoteDurationMS   *int64    `json:"-"`
	AudioMode          string    `json:"audio_mode"`
	Failure            string    `json:"failure,omitempty"`
	Segments           []Segment `gorm:"serializer:json" json:"segments,omitempty"`
	TranscriptRevision int       `gorm:"not null;default:0" json:"transcript_revision"`
	SemanticRows       []Segment `gorm:"serializer:json" json:"-"`
	Findings           []Finding `gorm:"serializer:json" json:"findings,omitempty"`
	UpdatedAt          time.Time `json:"updated_at"`
	CreatedAt          time.Time `json:"-"`
}

func (Job) TableName() string { return "call_quality_jobs" }

type Segment struct {
	ID      int    `json:"id"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Role    string `json:"role"`
	Text    string `json:"text"`
	Zh      string `json:"zh,omitempty"`
}

type Rule struct {
	ID         string   `gorm:"primaryKey" json:"id"`
	Scope      string   `gorm:"index" json:"-"`
	Version    int      `json:"version"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Direction  string   `json:"direction"`
	Window     int      `json:"window_seconds"`
	Phrases    []string `gorm:"serializer:json" json:"phrases"`
	Exclusions []string `gorm:"serializer:json" json:"exclusions"`
	UserIDs    []string `gorm:"serializer:json" json:"user_ids"`
	Enabled    bool     `json:"enabled"`
	Semantic   bool     `json:"semantic"`
}

func (Rule) TableName() string { return "call_quality_rules" }

type Finding struct {
	RuleID      string `json:"rule_id"`
	RuleVersion int    `json:"rule_version"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Result      string `json:"result"`
	StartMS     int64  `json:"start_ms"`
	EndMS       int64  `json:"end_ms"`
	SegmentIDs  []int  `json:"segment_ids,omitempty"`
	Reason      string `json:"reason"`
}

type Review struct {
	ID                 uint      `gorm:"primaryKey" json:"-"`
	CallID             string    `gorm:"index" json:"-"`
	RuleID             string    `json:"rule_id"`
	TranscriptRevision int       `gorm:"not null;default:0" json:"-"`
	Decision           string    `json:"decision"`
	Note               string    `json:"note,omitempty"`
	Reviewer           string    `json:"reviewer"`
	CreatedAt          time.Time `json:"created_at"`
}

func (Review) TableName() string { return "call_quality_reviews" }

type EnterpriseAccess struct {
	EnterpriseID string `gorm:"primaryKey" json:"enterprise_id"`
	Enabled      bool   `json:"enabled"`
}

func (EnterpriseAccess) TableName() string { return "call_quality_enterprise_access" }

func cleanPhrases(values []string) ([]string, error) {
	result := make([]string, 0, len(values))
	if len(values) > 30 {
		return nil, ErrRule
	}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if len([]rune(value)) > 150 || strings.ContainsFunc(value, unicode.IsControl) || normalize(value) == "" {
			return nil, ErrRule
		}
		result = append(result, value)
	}
	return result, nil
}

var ErrRule = errors.New("请填写有效的规则名称、类型、检查时段和匹配表达")
var ErrRuleUsers = errors.New("请选择至少一个有效的适用用户")

func (rule *Rule) Validate() error {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" || len([]rune(rule.Name)) > 120 || (rule.Kind != "required" && rule.Kind != "forbidden") ||
		(rule.Direction != "all" && rule.Direction != "inbound" && rule.Direction != "outbound") ||
		rule.Window < 0 || rule.Window > 1800 {
		return ErrRule
	}
	var err error
	if rule.Phrases, err = cleanPhrases(rule.Phrases); err != nil || len(rule.Phrases) == 0 {
		return ErrRule
	}
	if rule.Exclusions, err = cleanPhrases(rule.Exclusions); err != nil {
		return err
	}
	if len(rule.UserIDs) == 0 || len(rule.UserIDs) > 500 {
		return ErrRuleUsers
	}
	seen := make(map[string]bool, len(rule.UserIDs))
	ids := make([]string, 0, len(rule.UserIDs))
	for _, id := range rule.UserIDs {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > 128 {
			return ErrRuleUsers
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	rule.UserIDs = ids
	return nil
}

// CanAssessAgent requires a real local channel or a complete manual labeling
// of a legacy mixed transcript before it can be sent for agent-only review.
func CanAssessAgent(mode string, segments []Segment) bool {
	if mode != "both" && mode != "mixed" {
		return false
	}
	agent := false
	for _, segment := range segments {
		agent = agent || segment.Role == "agent"
		if mode == "mixed" && segment.Role != "agent" && segment.Role != "remote" {
			return false
		}
	}
	return agent
}

func normalize(text string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsPunct(c) || unicode.IsSpace(c) || unicode.IsSymbol(c) {
			return -1
		}
		return unicode.ToLower(c)
	}, text)
}

func Evaluate(rules []Rule, segments []Segment, mode, direction string, duration int64) []Finding {
	findings := make([]Finding, 0, len(rules))
	for _, rule := range rules {
		finding := scopedFinding(rule, mode, direction, duration)
		if finding.Result == "" {
			finding = matchRule(rule, segments, finding, duration)
		}
		findings = append(findings, finding)
	}
	return findings
}

func scopedFinding(rule Rule, mode, direction string, duration int64) Finding {
	finding := Finding{RuleID: rule.ID, RuleVersion: rule.Version, Name: rule.Name, Kind: rule.Kind, EndMS: duration}
	if rule.Window > 0 {
		finding.EndMS = min(duration, int64(rule.Window)*1000)
	}
	if rule.Direction != "all" && rule.Direction != direction {
		finding.Result, finding.Reason = "not_applicable", "通话方向不在规则适用范围"
	} else if mode != "both" {
		finding.Result, finding.Reason = "needs_review", "录音缺少可确认的坐席声道"
	}
	return finding
}

func matchRule(rule Rule, segments []Segment, finding Finding, duration int64) Finding {
	local := false
	for _, segment := range segments {
		if segment.Role != "agent" || segment.StartMS >= finding.EndMS {
			continue
		}
		if segment.EndMS > finding.EndMS {
			// A sentence straddling the rule boundary cannot establish the time of a particular phrase.
			finding.Result, finding.Reason = "needs_review", "检查时限落在一句话中，请回听确认"
			continue
		}
		local = true
		sentence := normalize(segment.Text)
		for _, phrase := range rule.Phrases {
			if matchesPhrase(sentence, normalize(phrase), rule.Exclusions) {
				finding.SegmentIDs = append(finding.SegmentIDs, segment.ID)
				break
			}
		}
	}
	switch {
	case len(finding.SegmentIDs) > 0 && rule.Kind == "forbidden":
		finding.Result, finding.Reason = "suspected", "坐席原文命中禁说表达"
	case len(finding.SegmentIDs) > 0:
		finding.Result, finding.Reason = "pass", "坐席原文命中必说表达"
	case finding.Result == "needs_review":
	case rule.Kind == "required" && rule.Window > 0 && duration < int64(rule.Window)*1000:
		finding.Result, finding.Reason = "needs_review", "录音在检查时限前结束"
	case !local:
		finding.Result, finding.Reason = "needs_review", "检查时段内没有可辨识的坐席语句"
	case rule.Kind == "required":
		finding.Result, finding.Reason = "suspected", "检查时段内未找到已配置的必说表达"
	default:
		finding.Result, finding.Reason = "pass", "未匹配到已配置的禁说表达"
	}
	return finding
}

// An exclusion only suppresses matches at the same position, including a negated phrase.
func matchesPhrase(sentence, phrase string, exclusions []string) bool {
	for cursor := 0; cursor < len(sentence); {
		found := strings.Index(sentence[cursor:], phrase)
		if found < 0 {
			break
		}
		start := cursor + found
		excluded := false
		for _, item := range exclusions {
			exclusion := normalize(item)
			if exclusion == "" {
				continue
			}
			for offset := max(0, start-len(exclusion)+1); offset <= start; {
				match := strings.Index(sentence[offset:], exclusion)
				if match < 0 || offset+match > start {
					break
				}
				offset += match
				if offset+len(exclusion) >= start+len(phrase) {
					excluded = true
					break
				}
				offset++
			}
			if excluded {
				break
			}
		}
		if !excluded {
			return true
		}
		cursor = start + len(phrase)
	}
	return false
}

func JSON(value any) (string, error) {
	data, err := json.Marshal(value)
	return string(data), err
}
