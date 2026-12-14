package cognition

type PromptBudget interface {
	InputLimit(int) int
	Estimate(ReasonerInput) Amount
}
