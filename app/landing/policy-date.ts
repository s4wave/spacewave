// formatPolicyLastUpdated formats a policy's effective date when set, falling
// back to its version string.
export function formatPolicyLastUpdated(
  effectiveDate: string | null | undefined,
  version: string,
): string {
  return effectiveDate
    ? `Effective date: ${effectiveDate}`
    : `Policy version: ${version}`
}
