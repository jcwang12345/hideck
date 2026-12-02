package callquality

import "testing"

func TestQualityRulesUseAgentAndObserveWindow(t *testing.T) {
	rules := []Rule{
		{ID: "intro", Version: 2, Kind: "required", Direction: "all", Window: 3, Phrases: []string{"customer service"}},
		{ID: "missed", Version: 1, Kind: "required", Direction: "outbound", Window: 6, Phrases: []string{"recording notice"}},
		{ID: "claim", Version: 1, Kind: "forbidden", Direction: "all", Phrases: []string{"guarantee a refund"}, Exclusions: []string{"cannot guarantee a refund"}},
	}
	rows := []Segment{
		{ID: 1, Role: "agent", StartMS: 300, EndMS: 2100, Text: "Hello, customer service here."},
		{ID: 2, Role: "agent", StartMS: 4000, EndMS: 5700, Text: "I cannot guarantee a refund."},
		{ID: 3, Role: "remote", StartMS: 4500, EndMS: 6500, Text: "Can you guarantee a refund? Recording notice."},
		{ID: 4, Role: "agent", StartMS: 8000, EndMS: 9600, Text: "I guarantee a refund."},
	}
	got := Evaluate(rules, rows, "both", "outbound", 10000)
	if got[0].Result != "pass" || got[0].RuleVersion != 2 || len(got[0].SegmentIDs) != 1 || got[0].SegmentIDs[0] != 1 {
		t.Fatalf("required evidence = %+v", got[0])
	}
	if got[1].Result != "suspected" || got[1].EndMS != 6000 || len(got[1].SegmentIDs) != 0 {
		t.Fatalf("missed requirement = %+v", got[1])
	}
	if got[2].Result != "suspected" || len(got[2].SegmentIDs) != 1 || got[2].SegmentIDs[0] != 4 {
		t.Fatalf("forbidden evidence = %+v", got[2])
	}
	if result := Evaluate(rules, rows[:1], "both", "outbound", 4000)[1]; result.Result != "needs_review" {
		t.Fatalf("short recording = %+v", result)
	}
	if result := Evaluate(rules, rows, "mixed", "outbound", 10000)[2]; result.Result != "needs_review" {
		t.Fatalf("uncertain speaker = %+v", result)
	}
	if !matchesPhrase(normalize("I cannot guarantee a refund, but I guarantee a refund."), normalize("guarantee a refund"), rules[2].Exclusions) {
		t.Fatal("an exclusion suppressed an independent match in the same sentence")
	}
}

func TestQualityAlignmentDoesNotHighlightLongSilence(t *testing.T) {
	sample := func(index int) int16 {
		millis := index / 8
		if (millis >= 500 && millis < 2500) || (millis >= 10000 && millis < 12000) {
			return 1000
		}
		return 0
	}
	windows := findSpeechWindows(sample, 15*8000, 8000)
	segments := []Segment{{StartMS: 0, EndMS: 7000}, {StartMS: 7000, EndMS: 15000}}
	alignSpeechWindows(segments, windows, 15000)
	if segments[0].StartMS != 360 || segments[0].EndMS != 2680 ||
		segments[1].StartMS != 9860 || segments[1].EndMS != 12180 {
		t.Fatalf("speech should align within 200 ms of actual audio: %+v", segments)
	}
}
