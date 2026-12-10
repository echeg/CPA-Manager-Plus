package alerting

import "testing"

// The cases mirror apps/web/src/features/quota/planWeight.test.ts (the
// reference). Differences by design: Claude always weighs 1 here, and plans
// the panel maps to null weigh 1, as quotaTotalsModel.ts does with `?? 1`.
func TestWeight(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		plan     string
		want     float64
	}{
		// planWeight.test.ts: Codex plans by their limit multiple of Pro 200.
		{"codex plus", ProviderCodex, "plus", 0.05},
		{"codex prolite", ProviderCodex, "prolite", 0.25},
		{"codex pro", ProviderCodex, "pro", 1},
		// planWeight.test.ts: plans without a known multiple (null -> 1).
		{"codex free", ProviderCodex, "free", 1},
		{"codex empty", ProviderCodex, "", 1},
		{"unknown provider", "kimi", "pro", 1},
		// Claude is unweighted on the server, whatever the plan.
		{"claude plan_pro", ProviderClaude, "plan_pro", 1},
		{"claude plan_max5", ProviderClaude, "plan_max5", 1},
		{"claude max_20x", ProviderClaude, "max_20x", 1},
		{"claude plan_team", ProviderClaude, "plan_team", 1},
		{"claude empty", ProviderClaude, "", 1},

		// Every alias from codex.ts that maps to a weighted canonical plan.
		{"codex pro-lite", ProviderCodex, "pro-lite", 0.25},
		{"codex pro_lite", ProviderCodex, "pro_lite", 0.25},
		{"codex pro_5x", ProviderCodex, "pro_5x", 0.25},
		{"codex pro_20x", ProviderCodex, "pro_20x", 1},
		{"codex self_serve_business_prolite", ProviderCodex, "self_serve_business_prolite", 0.25},
		{"codex business_premium_5x", ProviderCodex, "business_premium_5x", 0.25},

		// Aliases whose canonical plan has no weight.
		{"codex go", ProviderCodex, "go", 1},
		{"codex team", ProviderCodex, "team", 1},
		{"codex business", ProviderCodex, "business", 1},
		{"codex self_serve_business_usage_based", ProviderCodex, "self_serve_business_usage_based", 1},
		{"codex business_usage_based", ProviderCodex, "business_usage_based", 1},
		{"codex ent26", ProviderCodex, "ent26", 1},
		{"codex enterprise", ProviderCodex, "enterprise", 1},
		{"codex hc", ProviderCodex, "hc", 1},
		{"codex enterprise_cbp_automation", ProviderCodex, "enterprise_cbp_automation", 1},
		{"codex enterprise_automation", ProviderCodex, "enterprise_automation", 1},
		{"codex enterprise_cbp_usage_based", ProviderCodex, "enterprise_cbp_usage_based", 1},
		{"codex enterprise_usage_based", ProviderCodex, "enterprise_usage_based", 1},
		{"codex edu", ProviderCodex, "edu", 1},
		{"codex education", ProviderCodex, "education", 1},
		{"codex edu_plus", ProviderCodex, "edu_plus", 1},
		{"codex edu_pro", ProviderCodex, "edu_pro", 1},
		{"codex unknown", ProviderCodex, "galaxy_brain", 1},

		// Case and whitespace are ignored, for the plan and the provider.
		{"codex upper plus", ProviderCodex, "PLUS", 0.05},
		{"codex padded prolite", ProviderCodex, "  ProLite\t", 0.25},
		{"codex mixed self serve", ProviderCodex, " Self_Serve_Business_ProLite ", 0.25},
		{"codex whitespace only", ProviderCodex, "   ", 1},
		{"provider upper codex", " Codex ", "plus", 0.05},
		{"provider upper claude", "CLAUDE", "plus", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Weight(tt.provider, tt.plan); got != tt.want {
				t.Fatalf("Weight(%q, %q) = %v, want %v", tt.provider, tt.plan, got, tt.want)
			}
		})
	}
}

// Every alias must point at a canonical plan the table knows, so a typo in
// the alias table cannot silently weigh 1.
func TestCodexPlanAliasesCoverWeightedPlans(t *testing.T) {
	canonical := map[string]bool{}
	for alias, plan := range codexPlanAliases {
		if alias == "" || plan == "" {
			t.Fatalf("empty alias entry %q -> %q", alias, plan)
		}
		canonical[plan] = true
	}
	for plan := range codexPlanWeights {
		if !canonical[plan] {
			t.Fatalf("weighted plan %q has no alias", plan)
		}
	}
}
