package credit

// Costs is the credit price of each billable operation.
type Costs struct {
	RenderMix   int
	RenderFocus int
	RenderStems int
	// RenderAlternate is the first extra version of a render (native 19c).
	RenderAlternate int
	LyricsGenerate  int
	LyricsRewrite   int
	Master          int
	Import          int
}

// Operation names a billable operation.
type Operation string

const (
	OpRenderMix   Operation = "render_mix"
	OpRenderFocus Operation = "render_focus"
	OpRenderStems Operation = "render_stems"
	// OpRenderAlternate is a ledger render debit stored under reason render_mix.
	OpRenderAlternate Operation = "render_alternate"
	OpLyricsGenerate  Operation = "lyrics_generate"
	OpLyricsRewrite   Operation = "lyrics_rewrite"
	OpMaster          Operation = "master"
	OpImport          Operation = "import_separate"
)

// Of returns the cost of op, or 0 for an unknown operation.
func (c Costs) Of(op Operation) int {
	switch op {
	case OpRenderMix:
		return c.RenderMix
	case OpRenderFocus:
		return c.RenderFocus
	case OpRenderStems:
		return c.RenderStems
	case OpRenderAlternate:
		return c.RenderAlternate
	case OpLyricsGenerate:
		return c.LyricsGenerate
	case OpLyricsRewrite:
		return c.LyricsRewrite
	case OpMaster:
		return c.Master
	case OpImport:
		return c.Import
	default:
		return 0
	}
}

// Tier is a plan tier.
type Tier string

// Plan tiers.
const (
	TierPlus Tier = "plus"
	TierPro  Tier = "pro"
)

// LotSource is where a credit lot came from (credit.lots.source).
type LotSource string

// Lot sources (DB values).
const (
	LotPlan     LotSource = "plan"
	LotCampaign LotSource = "campaign"
	LotPack     LotSource = "pack"
	LotAdmin    LotSource = "admin"
)

func (s LotSource) valid() bool {
	switch s {
	case LotPlan, LotCampaign, LotPack, LotAdmin:
		return true
	}
	return false
}

// movementKinds maps a ledger movement kind (credit.movements.kind) to its
// API name. The API names are a wire contract and differ from the stored
// kinds for the plan, campaign and admin kinds.
var movementKinds = map[string]string{
	"render":          "render",
	"render_refund":   "render_refund",
	"lyrics":          "lyrics",
	"lyrics_refund":   "lyrics_refund",
	"master":          "master",
	"master_refund":   "master_refund",
	"campaign":        "campaign_gift",
	"pack":            "pack",
	"plan_refill":     "plan_refill",
	"plan_expiry":     "plan_end",
	"plan_lapse":      "plan_expire",
	"campaign_expiry": "gift_expire",
	"admin":           "admin_adjust",
	"admin_expiry":    "admin_expire",
	"store_refund":    "store_refund",
}

// MovementKind maps a ledger movement kind (credit.movements.kind) to its API
// name. An unknown kind is returned unchanged.
func MovementKind(kind string) string {
	if k, ok := movementKinds[kind]; ok {
		return k
	}
	return kind
}
