import {
  SharedObjectHealthCommonReason,
  SharedObjectHealthStatus,
  type SharedObjectHealth,
} from '@s4wave/core/sobject/sobject.pb.js'

// errorText returns an error's own words, or a plain fallback when it has
// none.
export function errorText(err: unknown): string {
  if (err instanceof Error && err.message) return err.message
  if (typeof err === 'string' && err) return err
  return 'Something went wrong.'
}

// orgFailure leads an error with what didn't happen, so the owner reads the
// outcome before the error's own words.
export function orgFailure(lead: string, err: unknown): string {
  return `${lead}: ${errorText(err)}`
}

// countLabel counts things in words, such as 1 member or 3 members.
export function countLabel(n: number, one: string, many: string): string {
  return `${n} ${n === 1 ? one : many}`
}

// inviteUsesLabel says how often an invite link has been used.
export function inviteUsesLabel(uses?: number, maxUses?: number): string {
  const n = uses ?? 0
  if (maxUses) return `Used ${n} of ${maxUses} times`
  if (n === 0) return 'Not used yet'
  if (n === 1) return 'Used once'
  return `Used ${n} times`
}

// deleteBlockedReason says why Delete waits while the organization still
// owns spaces, or that the deletion is final.
export function deleteBlockedReason(spaceCount: number): string {
  if (spaceCount > 0) {
    return `Remove or move its ${countLabel(spaceCount, 'space', 'spaces')} first.`
  }
  return "This can't be undone."
}

// missingBillingLead says what an organization without a billing account
// can't do, and who can fix it.
export function missingBillingLead(isOwner: boolean): string {
  const lead =
    'This organization has no billing account, so no one can create spaces in it yet.'
  return isOwner ? lead : `${lead} Ask an owner to set up billing.`
}

// OrgRecoverySummary is what the Recovery lens says about the
// organization's shared data.
export interface OrgRecoverySummary {
  tone: 'loading' | 'degraded' | 'closed'
  title: string
  description: string
  hint: string
}

// stillOpens reassures the owner that the organization's spaces still open.
const stillOpens = 'Its spaces still open from your space list.'

// repairOrReset says what Repair and Reset each do.
const repairOrReset =
  "Repair tries again and keeps what's there. Reset discards the damaged data and starts it fresh, and can't be undone."

// orgRecoverySummary describes the health of the organization's shared data
// in plain words: what happened, and which press to try first.
export function orgRecoverySummary(
  health?: SharedObjectHealth | null,
): OrgRecoverySummary {
  if (!health) {
    return {
      tone: 'closed',
      title: "Organization data didn't load",
      description: `Spacewave couldn't open this organization's shared data. ${stillOpens}`,
      hint: repairOrReset,
    }
  }
  if (health.status === SharedObjectHealthStatus.LOADING) {
    return {
      tone: 'loading',
      title: 'Checking organization data',
      description:
        "Spacewave is still checking and opening this organization's shared data.",
      hint: '',
    }
  }
  if (
    health.commonReason ===
    SharedObjectHealthCommonReason.INITIAL_STATE_REJECTED
  ) {
    return {
      tone: 'closed',
      title: 'Organization data failed its check',
      description: `This organization's shared data didn't pass verification, so Spacewave stopped opening it. ${stillOpens}`,
      hint: repairOrReset,
    }
  }
  if (health.commonReason === SharedObjectHealthCommonReason.BLOCK_NOT_FOUND) {
    return {
      tone: 'closed',
      title: 'Part of the organization data is missing',
      description:
        "Spacewave couldn't find a piece of this organization's shared data.",
      hint: 'If another device may still be syncing, wait and press Repair. Otherwise repair or reset it.',
    }
  }
  if (health.status === SharedObjectHealthStatus.DEGRADED) {
    return {
      tone: 'degraded',
      title: 'Organization data partly loaded',
      description:
        "Some of this organization's shared data opened, and Spacewave found a problem it can try to fix.",
      hint: 'Press Repair first: it tries again without discarding anything.',
    }
  }
  return {
    tone: 'closed',
    title: "Organization data didn't load",
    description: `Spacewave couldn't open this organization's shared data. ${stillOpens}`,
    hint: repairOrReset,
  }
}

// ownerOnlyRecovery says why a member can't repair or reset the
// organization's data.
export const ownerOnlyRecovery =
  'Only an owner of this organization can repair or reset its data.'

// repairNeedsUnlock says why a repair stopped short: it needs the account's
// keys unlocked.
export const repairNeedsUnlock =
  'Repair needs your account unlocked. Unlock it and try again.'
