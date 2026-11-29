package grpcapi

import (
	"context"
	"net/http/httptest"
	"testing"

	pb "github.com/ai-process/ktms/gen/ktms/v1"
	"github.com/ai-process/ktms/internal/apikeys"
	"github.com/ai-process/ktms/internal/proxydb"
)

// Judge and EvaluateRollouts without needs take a rule asking general: basic,
// and its chain drops a model without a general level, as with the need sent.
func TestJudgeWithoutNeedsTakesABasicRule(t *testing.T) {
	fake := &fakeRolloutServer{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	coder := judgeModel("coder", srv.URL)
	coder.Efforts, coder.Competencies = nil, map[string]string{"code": "expert"}
	basic := judgeModel("basic", srv.URL)
	basic.Efforts, basic.Competencies = nil, map[string]string{"general": "basic"}
	node := &proxydb.Rule{Name: "judge-node", Priority: 170, Needs: map[string]string{"general": "basic"},
		Attributes: map[string]string{"modality": "judge", "probe": "node"}, Enabled: true, Use: []string{"coder", "basic"}}
	s := newJudgeServer(t, []*proxydb.Model{coder, basic}, []*proxydb.Rule{node}, nil)
	attrs := map[string]string{"probe": "node"}

	for _, needs := range []map[string]string{nil, {"general": "basic"}} {
		resp, err := s.Judge(testIdentity(), &pb.JudgeRequest{StateJson: `{}`, Questions: nounQuestion(), Attributes: attrs, Needs: needs})
		if err != nil {
			t.Fatalf("needs %v: %v", needs, err)
		}
		if resp.GetMatchedRule() != "judge-node" || resp.GetResolvedModel() != "basic" {
			t.Errorf("needs %v: rule %q model %q, want judge-node and basic", needs, resp.GetMatchedRule(), resp.GetResolvedModel())
		}
	}
	resp, err := s.EvaluateRollouts(testIdentity(), &pb.EvaluateRolloutsRequest{
		StateJson:  `{}`,
		Attributes: attrs,
		Candidates: []*pb.RolloutCandidate{{Id: "a", ActionText: "x"}, {Id: "b", ActionText: "y"}},
		Criteria:   map[string]*pb.JudgeQuestion{"eval": {Type: pb.JudgeType_JUDGE_TYPE_SCORE, Instructions: "rate", Levels: []string{"bad", "good"}}},
	})
	if err != nil {
		t.Fatalf("EvaluateRollouts: %v", err)
	}
	if resp.GetResolvedModel() != "basic" || resp.GetMatchedRule() != "judge-node" {
		t.Errorf("EvaluateRollouts: rule %q model %q, want judge-node and basic", resp.GetMatchedRule(), resp.GetResolvedModel())
	}
	// ExplainRoute shows the same: the rule, coder dropped at the general level, the need routed on.
	ex := s.ExplainRoute(context.Background(), &apikeys.Identity{KeyID: "key1", Name: "generation", Scopes: []string{apikeys.ScopeGenerate}},
		&pb.ExplainRouteRequest{Modality: "judge", Attributes: attrs})
	if ex.GetRule() != "judge-node" || len(ex.GetModels()) != 1 || ex.GetModels()[0] != "basic" || ex.GetNeeds()["general"] != "basic" {
		t.Errorf("ExplainRoute: rule %q models %v needs %v (%s)", ex.GetRule(), ex.GetModels(), ex.GetNeeds(), ex.GetError())
	}
}
