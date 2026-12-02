package callquality

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
