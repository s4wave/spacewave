// PRIMARY_SETTLE_MS is how long the primary button ignores taps after its
// action changes. A double tap on GO, or a tap that lands as the run reaches a
// gate, would otherwise press the action that replaced the one the operator
// aimed at: HOLD after GO, or RELEASE GATE after HOLD.
export const PRIMARY_SETTLE_MS = 500
