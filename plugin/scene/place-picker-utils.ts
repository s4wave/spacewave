import { SpatialTag, SpatialTagFamily } from '@s4wave/sdk/scene/scene.pb.js'

// tagFamilies are the families a person can print, most common first, with
// the names the AprilTag library gives them.
export const tagFamilies: readonly [SpatialTagFamily, string][] = [
  [SpatialTagFamily.TAG36H11, 'tag36h11'],
  [SpatialTagFamily.TAG25H9, 'tag25h9'],
  [SpatialTagFamily.TAG16H5, 'tag16h5'],
  [SpatialTagFamily.TAG_STANDARD41H12, 'tagStandard41h12'],
]

// tagLabel is a tag's family and number, as printed under it.
export function tagLabel(tag: SpatialTag): string {
  const family = tagFamilies.find(([f]) => f === tag.family)?.[1] ?? 'tag'
  return `${family} #${tag.tagId ?? 0}`
}
