/** Kind is what a token is. A theme gives each kind its color and weight. */
// oxlint-disable-next-line no-redeclare
export const Kind = {
  Text: 0,
  Keyword: 1,
  Type: 2,
  Constant: 3,
  Number: 4,
  String: 5,
  Comment: 6,
  Doc: 7,
  Function: 8,
  Attribute: 9,
  Escape: 10,
  Open: 11,
  Close: 12,
  Heading: 13,
  Link: 14,
  Strong: 15,
  Tag: 16,
  Property: 17,
  Inserted: 18,
  Deleted: 19,
  Meta: 20,
} as const

export type Kind = (typeof Kind)[keyof typeof Kind]
