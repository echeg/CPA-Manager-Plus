package alerting

import "strings"

// codexPlanAliases maps a trimmed, lower-cased raw Codex plan type (as sent in
// X-Codex-Plan-Type) to its canonical plan. Copied from the panel's
// apps/web/src/utils/plans/providers/codex.ts (CODEX_PLAN_DESCRIPTORS); keep
// the two tables in sync.
var codexPlanAliases = map[string]string{
	"free":                            "free",
	"go":                              "go",
	"plus":                            "plus",
	"prolite":                         "pro_5x",
	"pro-lite":                        "pro_5x",
	"pro_lite":                        "pro_5x",
	"pro_5x":                          "pro_5x",
	"pro":                             "pro_20x",
	"pro_20x":                         "pro_20x",
	"team":                            "team",
	"self_serve_business_prolite":     "business_premium_5x",
	"self_serve_business_usage_based": "business_usage_based",
	"business_premium_5x":             "business_premium_5x",
	"business_usage_based":            "business_usage_based",
	"business":                        "business",
	"ent26":                           "enterprise",
	"enterprise":                      "enterprise",
	"hc":                              "enterprise",
	"enterprise_cbp_automation":       "enterprise_automation",
	"enterprise_automation":           "enterprise_automation",
	"enterprise_cbp_usage_based":      "enterprise_usage_based",
	"enterprise_usage_based":          "enterprise_usage_based",
	"edu":                             "edu",
	"education":                       "edu",
	"edu_plus":                        "edu_plus",
	"edu_pro":                         "edu_pro",
}

// codexPlanWeights is the share of the top Codex plan's (Pro 20x) limits one
// credential holds, from apps/web/src/features/quota/planWeight.ts
// (LIMIT_WEIGHTS.codex). Canonical plans missing here weigh 1.
var codexPlanWeights = map[string]float64{
	"plus":                0.05,
	"pro_5x":              0.25,
	"business_premium_5x": 0.25,
	"pro_20x":             1,
}

// Weight returns the forecast weight of one credential. Claude credentials
// always weigh 1 (there is no server-side Claude plan probe). Codex
// credentials weigh by their plan type; an unknown or empty plan weighs 1,
// matching the panel's `planWeights[index] ?? 1` in quotaTotalsModel.ts.
func Weight(provider, rawPlan string) float64 {
	if strings.ToLower(strings.TrimSpace(provider)) != ProviderCodex {
		return 1
	}
	canonical, ok := codexPlanAliases[strings.ToLower(strings.TrimSpace(rawPlan))]
	if !ok {
		return 1
	}
	if weight, ok := codexPlanWeights[canonical]; ok {
		return weight
	}
	return 1
}
