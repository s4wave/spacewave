import { useEffect, useEffectEvent, useRef } from 'react'
import { useLexicalComposerContext } from '@lexical/react/LexicalComposerContext'
import {
  $createRangeSelection,
  $getRoot,
  $getSelection,
  $isElementNode,
  $isRangeSelection,
  $setSelection,
  CLEAR_HISTORY_COMMAND,
  SKIP_DOM_SELECTION_TAG,
  type LexicalNode,
  type PointType,
} from 'lexical'

import { moveIndex } from '../line-merge.js'
import { NOTE_LOAD_TAG } from './note-load-tag.js'
import { $importNote } from './note-markdown.js'

interface LoadPluginProps {
  // load changes each time the editor must show a new stored text.
  load: number
  // content is that text.
  content: string
}

/**
 * LoadPlugin replaces the editor's text when another writer's version is
 * loaded into the open note. The cursor stays with the text around it. The
 * undo history starts over, because undoing past the load would remove the
 * other writer's change.
 */
function LoadPlugin({ load, content }: LoadPluginProps) {
  const [editor] = useLexicalComposerContext()
  const loaded = useRef(load)

  const replaceContent = useEffectEvent(() => {
    // Leave the page's focus where it is when the person is not typing here.
    const root = editor.getRootElement()
    const focused = !!root?.contains(document.activeElement)
    const tag = focused
      ? NOTE_LOAD_TAG
      : [NOTE_LOAD_TAG, SKIP_DOM_SELECTION_TAG]

    // Replace the blocks, then put the cursor back beside the same text.
    editor.update(
      () => {
        const before = $blockTexts()
        const selection = $getSelection()
        const range = $isRangeSelection(selection)
          ? [selection.anchor, selection.focus].map($placeOf)
          : null
        $importNote(content)
        $selectPlaces(range?.map((place) => movePlace(before, place)) ?? null)
      },
      { tag, discrete: true },
    )
    editor.dispatchCommand(CLEAR_HISTORY_COMMAND, undefined)
  })

  useEffect(() => {
    if (loaded.current === load) return
    loaded.current = load
    replaceContent()
  }, [load])

  return null
}

// Place is a cursor position as a top-level block and a text offset within it,
// which outlives the nodes that a load replaces.
interface Place {
  block: number
  offset: number
}

// $blockTexts returns the text of each top-level block.
function $blockTexts(): string[] {
  return $getRoot()
    .getChildren()
    .map((block) => block.getTextContent())
}

// $textNodesOf returns the text nodes of a block in order.
function $textNodesOf(block: LexicalNode | null) {
  return $isElementNode(block) ? block.getAllTextNodes() : []
}

// $placeOf finds the place of a selection point. A point on an element, such
// as an empty line, counts as the start of its block.
function $placeOf(point: PointType): Place {
  const node = point.getNode()
  const block = node.getTopLevelElement()
  let offset = 0
  for (const text of $textNodesOf(block)) {
    if (text.is(node)) {
      offset += point.offset
      return { block: block?.getIndexWithinParent() ?? 0, offset }
    }
    offset += text.getTextContentSize()
  }
  return { block: block?.getIndexWithinParent() ?? 0, offset: 0 }
}

// movePlace moves a place in the blocks before a load to the same text after.
function movePlace(before: string[], place: Place): Place {
  // Follow the end of the block, so a block inserted ahead of it is passed.
  const after = $blockTexts()
  const block = Math.max(0, moveIndex(before, after, place.block + 1) - 1)
  const offset = moveIndex(
    before[place.block] ?? '',
    after[block] ?? '',
    place.offset,
  )
  return { block, offset }
}

// $selectPlaces selects from the first place to the second, or nothing.
function $selectPlaces(places: Place[] | null) {
  if (!places) {
    $setSelection(null)
    return
  }
  const selection = $createRangeSelection()
  const points = [selection.anchor, selection.focus]
  places.forEach((place, i) => $setPoint(points[i], place))
  $setSelection(selection)
}

// $setPoint moves a selection point to a place.
function $setPoint(point: PointType, place: Place) {
  const block = $getRoot().getChildAtIndex(place.block)
  let left = place.offset
  const texts = $textNodesOf(block)
  for (const text of texts) {
    const size = text.getTextContentSize()
    if (left <= size) {
      point.set(text.getKey(), left, 'text')
      return
    }
    left -= size
  }
  const last = texts.at(-1)
  if (last) point.set(last.getKey(), last.getTextContentSize(), 'text')
  else if ($isElementNode(block)) point.set(block.getKey(), 0, 'element')
  else point.set($getRoot().getKey(), place.block, 'element')
}

export default LoadPlugin
