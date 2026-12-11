// ORG_ROLE_OWNER and ORG_ROLE_MEMBER are the RBAC role IDs for organizations
// (matching cloud role bindings).
export const ORG_ROLE_OWNER = 'org:owner'
export const ORG_ROLE_MEMBER = 'org:member'

// OrgDetailsLens is one lens of the Organization Inspector. Recovery shows
// only while the organization root is degraded; Billing only to owners.
export type OrgDetailsLens = 'recovery' | 'members' | 'billing' | 'settings'

// ORG_DETAILS_NAMESPACE and ORG_DETAILS_LENS_KEY address the persisted lens,
// which the dashboard's issue banner sets to open Recovery.
export const ORG_DETAILS_NAMESPACE = ['org-details']
export const ORG_DETAILS_LENS_KEY = 'lens'
