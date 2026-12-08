package callquality

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClassReminderUsesExactCourseAndTime(t *testing.T) {
	input := OutreachDraft{Scene: "class reminder", CourseName: "基础数学", ClassTime: "北京时间2027年2月3日19点30分"}
	for _, tt := range []struct {
		name  string
		reply string
		want  string
	}{
		{"complete", "提醒您，{{course_name}}将于{{class_time}}开始。", "提醒您，基础数学将于北京时间2027年2月3日19点30分开始。"},
		{"missing class time", "提醒您参加{{course_name}}。", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
				var payload struct{ Messages []struct{ Content string } }
				var draft OutreachDraft
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 ||
					json.Unmarshal([]byte(payload.Messages[1].Content), &draft) != nil || draft != input {
					t.Error("DeepSeek did not receive the exact course details")
				}
				reply, _ := json.Marshal(map[string]string{"text": tt.reply})
				_ = json.NewEncoder(writer).Encode(map[string]any{"choices": []any{map[string]any{
					"finish_reason": "stop", "message": map[string]string{"content": string(reply)},
				}}})
			}))
			defer server.Close()
			model := DeepSeek{key: "test", endpoint: server.URL}
			text, err := model.DraftOutreach(t.Context(), input)
			if text != tt.want || (err == nil) != (tt.want != "") {
				t.Fatalf("DraftOutreach() = %q, %v; want %q", text, err, tt.want)
			}
		})
	}
}

func TestAIVoiceDraftUsesHealthContextWithoutRepeatingIt(t *testing.T) {
	input := OutreachDraft{Scene: "general follow-up reminder", HealthCondition: "恢复期间容易疲劳，电话 +12025550199"}
	for _, reply := range []string{"有一项回访提醒，您方便时请留意。", "恢复期间容易疲劳，电话 [已脱敏]"} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
			var payload struct{ Messages []struct{ Content string } }
			var draft OutreachDraft
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 ||
				json.Unmarshal([]byte(payload.Messages[1].Content), &draft) != nil {
				t.Error("DeepSeek did not receive a draft request")
				return
			}
			if draft.HealthCondition != "恢复期间容易疲劳，电话 [已脱敏]" ||
				!strings.Contains(payload.Messages[0].Content, "warm, concise") {
				t.Error("Draft request did not contain redacted health context and the intended tone")
			}
			content, _ := json.Marshal(map[string]string{"text": reply})
			_ = json.NewEncoder(writer).Encode(map[string]any{"choices": []any{map[string]any{
				"finish_reason": "stop", "message": map[string]string{"content": string(content)},
			}}})
		}))
		model := DeepSeek{key: "test", endpoint: server.URL}
		text, err := model.DraftOutreach(t.Context(), input)
		server.Close()
		if strings.Contains(reply, "疲劳") {
			if err == nil || text != "" {
				t.Fatal("Model output repeating the health condition was accepted")
			}
		} else if err != nil || text != reply {
			t.Fatalf("Warm reminder failed: %q, %v", text, err)
		}
	}
}

func TestSemanticEvidenceRejectsTheOtherSpeaker(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 ||
			strings.Contains(payload.Messages[1].Content, "customer statement") || strings.Contains(payload.Messages[1].Content, "2025550199") {
			t.Error("semantic request did not restrict speaker or mask the number")
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"choices": []any{map[string]any{
			"finish_reason": "stop", "message": map[string]string{"content": `{"found":true,"evidence":[2]}`},
		}}})
	}))
	defer model.Close()
	semantic := DeepSeek{key: "test", endpoint: model.URL}
	rules := []Rule{{ID: "r1", Kind: "forbidden", Direction: "all", Semantic: true, Phrases: []string{"refund"}}}
	rows := []Segment{
		{ID: 1, StartMS: 10, EndMS: 1000, Role: "agent", Text: "Call me at 2025550199."},
		{ID: 2, StartMS: 1010, EndMS: 2000, Role: "remote", Text: "customer statement"},
	}
	findings := semantic.Assess(t.Context(), rules, rows[:1], "both", "outbound", 2000)
	if findings[0].Result != "needs_review" || len(findings[0].SegmentIDs) != 0 {
		t.Fatalf("invalid model evidence was used: %+v", findings[0])
	}
}

func TestSemanticRuleByDefaultWithApprovedParaphrase(t *testing.T) {
	requests := 0
	model := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		var payload struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 ||
			strings.Contains(payload.Messages[1].Content, "unredacted-name") ||
			!strings.Contains(payload.Messages[1].Content, "this conversation will be recorded") {
			t.Error("semantic request did not use only the approved phrasing")
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"choices": []any{map[string]any{
			"finish_reason": "stop", "message": map[string]string{"content": `{"found":true,"evidence":[1]}`},
		}}})
	}))
	defer model.Close()
	semantic := DeepSeek{key: "test", endpoint: model.URL}
	rules := []Rule{{ID: "record", Kind: "required", Direction: "all", Phrases: []string{"recording notice"}}}
	approved := []Segment{{ID: 1, StartMS: 50, EndMS: 3000, Role: "agent", Text: "Hello [name], this conversation will be recorded."}}
	if finding := semantic.Assess(t.Context(), rules, nil, "both", "outbound", 4000)[0]; finding.Result != "needs_review" {
		t.Fatalf("unapproved data produced a verdict: %+v", finding)
	}
	if finding := (DeepSeek{}).Assess(t.Context(), rules, approved, "both", "outbound", 4000)[0]; finding.Result != "needs_review" {
		t.Fatalf("missing DeepSeek produced a verdict: %+v", finding)
	}
	if finding := semantic.Assess(t.Context(), rules, approved, "both", "outbound", 4000)[0]; finding.Result != "pass" || len(finding.SegmentIDs) != 1 {
		t.Fatalf("default semantic matching did not recognize the paraphrase: %+v", finding)
	}
	approved[0].Text = "[无法脱敏]"
	if finding := semantic.Assess(t.Context(), rules, approved, "both", "outbound", 4000)[0]; finding.Result != "needs_review" {
		t.Fatalf("fully redacted segment produced a verdict: %+v", finding)
	}
	if requests != 1 {
		t.Fatalf("expected one approved request, got %d", requests)
	}
}
