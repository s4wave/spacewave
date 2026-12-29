import {
  $createCodeHighlightNode,
  $isCodeHighlightNode,
  $isCodeNode,
  $plainifyCodeContent,
  CodeHighlightNode,
  CodeNode,
  registerCodeGutter,
  registerCodeIndentation,
} from '@lexical/code-core'
import {
  $createLineBreakNode,
  $createTabNode,
  $createTextNode,
  $getNodeByKey,
  $getSelection,
  $isLineBreakNode,
  $isRangeSelection,
  $isTabNode,
  $isTextNode,
  $onUpdate,
  mergeRegister,
  TextNode,
  tokenizeRawText,
  type LexicalEditor,
  type LexicalNode,
  type NodeKey,
  type PointType,
} from 'lexical'

import { spectrum, type Theme } from '@s4wave/code/html.js'
import {
  Kind,
  languages,
  plain,
  tokenize,
  type Language,
} from '@s4wave/code/languages.js'

const SPECTRUM_THEME_NAME = 'spectrum'

interface TransformState {
  didTransform: boolean
  nodesCurrentlyHighlighting: Set<NodeKey>
}

interface ResolvedCodePoint {
  key: NodeKey
  offset: number
  type: 'text' | 'element'
}

// resolveCodeLanguage returns the registered grammar for a CodeNode language, or plain.
function resolveCodeLanguage(language: string | null | undefined): Language {
  const name = language?.trim()
  return name ? languages.get(name) : plain
}

// tokenStyleCss formats inline CSS for a token kind and bracket nesting depth.
function tokenStyleCss(kind: Kind, depth: number, theme: Theme): string {
  if (kind === Kind.Open || kind === Kind.Close) {
    const color = theme.depths[depth % theme.depths.length]
    return color ? `color: ${color};` : ''
  }

  if (kind === Kind.Text) {
    return ''
  }

  const style = theme.styles[kind]
  if (!style) {
    return ''
  }

  return `color: ${style.color};${style.bold ? ' font-weight: 700;' : ''}`
}

// $tokenizeCodeNode highlights a Lexical CodeNode synchronously using
// @s4wave/code languages and returns its flat inline children.
function $tokenizeCodeNode(
  codeNode: CodeNode,
  theme: Theme = spectrum,
): LexicalNode[] {
  // Keep every Notes code block styled in the spectrum surface palette.
  const blockStyle = `background-color: ${theme.background}; color: ${theme.foreground};`
  if (codeNode.getTheme() !== SPECTRUM_THEME_NAME) {
    codeNode.setTheme(SPECTRUM_THEME_NAME)
  }
  if (codeNode.getStyle() !== blockStyle) {
    codeNode.setStyle(blockStyle)
  }

  // Fall back to plain code highlight nodes when no known grammar applies.
  const language = resolveCodeLanguage(codeNode.getLanguage())
  if (language === plain) {
    if (codeNode.getIsSyntaxHighlightSupported()) {
      codeNode.setIsSyntaxHighlightSupported(false)
    }
    return $plainifyCodeContent(codeNode.getTextContent())
  }

  // Mark the node supported and tokenize lines synchronously in one pass.
  if (!codeNode.getIsSyntaxHighlightSupported()) {
    codeNode.setIsSyntaxHighlightSupported(true)
  }
  const lines = tokenize(codeNode.getTextContent().split(/\r?\n/), language)
  const nodes: LexicalNode[] = []
  let depth = 0

  // Emit CodeHighlightNode, TabNode, and LineBreakNode children preserving tabs.
  for (let lineIndex = 0; lineIndex < lines.length; lineIndex++) {
    if (lineIndex > 0) {
      nodes.push($createLineBreakNode())
    }
    const line = lines[lineIndex]
    let from = 0
    for (let i = 0; i < line.tokens.length; i += 2) {
      const end = line.tokens[i]
      const kind = line.tokens[i + 1] as Kind
      const raw = line.text.slice(from, end)
      if (kind === Kind.Close) {
        depth = Math.max(0, depth - 1)
      }
      const style = tokenStyleCss(kind, depth, theme)
      if (kind === Kind.Open) {
        depth++
      }
      tokenizeRawText(raw, {
        linebreak: () => nodes.push($createLineBreakNode()),
        tab: () => nodes.push($createTabNode()),
        text: (part) => {
          const highlightNode = $createCodeHighlightNode(part)
          if (style) {
            highlightNode.setStyle(style)
          }
          nodes.push(highlightNode)
        },
      })
      from = end
    }
  }

  return nodes
}

// areHighlightNodesEqual compares two flat CodeNode children for minimal splicing.
function areHighlightNodesEqual(
  nodeA: LexicalNode,
  nodeB: LexicalNode,
): boolean {
  return (
    ($isCodeHighlightNode(nodeA) &&
      $isCodeHighlightNode(nodeB) &&
      nodeA.__text === nodeB.__text &&
      nodeA.__highlightType === nodeB.__highlightType &&
      nodeA.__style === nodeB.__style) ||
    ($isTabNode(nodeA) && $isTabNode(nodeB)) ||
    ($isLineBreakNode(nodeA) && $isLineBreakNode(nodeB))
  )
}

// getDiffRange finds the minimal slice in prevNodes to replace with nextNodes.
function getDiffRange(
  prevNodes: LexicalNode[],
  nextNodes: LexicalNode[],
): {
  from: number
  nodesForReplacement: LexicalNode[]
  to: number
} {
  // Skip matching prefix nodes so untouched tokens stay mounted.
  let leadingMatch = 0
  while (
    leadingMatch < prevNodes.length &&
    leadingMatch < nextNodes.length &&
    areHighlightNodesEqual(prevNodes[leadingMatch], nextNodes[leadingMatch])
  ) {
    leadingMatch++
  }

  // Skip matching suffix nodes after the changed region.
  const prevLen = prevNodes.length
  const nextLen = nextNodes.length
  const maxTrailingMatch = Math.min(prevLen, nextLen) - leadingMatch
  let trailingMatch = 0
  while (
    trailingMatch < maxTrailingMatch &&
    areHighlightNodesEqual(
      prevNodes[prevLen - trailingMatch - 1],
      nextNodes[nextLen - trailingMatch - 1],
    )
  ) {
    trailingMatch++
  }

  return {
    from: leadingMatch,
    to: prevLen - trailingMatch,
    nodesForReplacement: nextNodes.slice(leadingMatch, nextLen - trailingMatch),
  }
}

// $getCodePointOffset computes the character offset of point inside node, or
// null when point lies outside node.
function $getCodePointOffset(node: CodeNode, point: PointType): number | null {
  const pointNode = point.getNode()
  if (pointNode !== node && !node.isParentOf(pointNode)) {
    return null
  }

  if (pointNode === node && point.type === 'element') {
    return node
      .getChildren()
      .slice(0, point.offset)
      .reduce((offset, child) => offset + child.getTextContentSize(), 0)
  }

  return (
    point.offset +
    pointNode
      .getPreviousSiblings()
      .reduce((offset, sibling) => offset + sibling.getTextContentSize(), 0)
  )
}

// $resolveCodePoint maps a character offset inside node back to a post-splice
// Lexical text or element point.
function $resolveCodePoint(
  node: CodeNode,
  targetOffset: number,
): ResolvedCodePoint {
  let remaining = Math.max(0, targetOffset)
  const children = node.getChildren()

  for (let index = 0; index < children.length; index++) {
    const child = children[index]
    if ($isLineBreakNode(child) || $isTabNode(child)) {
      if (remaining === 0) {
        return { key: node.getKey(), offset: index, type: 'element' }
      }
      remaining -= 1
    } else if ($isTextNode(child)) {
      const size = child.getTextContentSize()
      if (size >= remaining) {
        return { key: child.getKey(), offset: remaining, type: 'text' }
      }
      remaining -= size
    }
  }

  return { key: node.getKey(), offset: children.length, type: 'element' }
}

// $updateAndRetainSelection runs a CodeNode splice while keeping both anchor
// and focus selection points at their exact character offsets.
function $updateAndRetainSelection(
  nodeKey: NodeKey,
  updateFn: () => boolean,
): void {
  // Bail out if the target CodeNode is no longer attached to the tree.
  const node = $getNodeByKey(nodeKey)
  if (!$isCodeNode(node) || !node.isAttached()) {
    return
  }

  // Run the update directly when selection is absent or neither endpoint is in node.
  const selection = $getSelection()
  if (!$isRangeSelection(selection)) {
    updateFn()
    return
  }
  const anchorOffset = $getCodePointOffset(node, selection.anchor)
  const focusOffset = $getCodePointOffset(node, selection.focus)
  if (anchorOffset === null && focusOffset === null) {
    updateFn()
    return
  }

  // Apply the child splice and exit early if nothing changed.
  const hasChanges = updateFn()
  if (!hasChanges) {
    return
  }

  // Restore each endpoint that belongs to this CodeNode independently.
  if (anchorOffset !== null) {
    const resolved = $resolveCodePoint(node, anchorOffset)
    selection.anchor.set(resolved.key, resolved.offset, resolved.type)
  }
  if (focusOffset !== null) {
    const resolved = $resolveCodePoint(node, focusOffset)
    selection.focus.set(resolved.key, resolved.offset, resolved.type)
  }
}

// $codeNodeTransform re-tokenizes a dirty CodeNode once per Lexical update.
function $codeNodeTransform(
  theme: Theme,
  transformState: TransformState,
  node: CodeNode,
): void {
  // Deduplicate repeated transform invocations on the same CodeNode per commit.
  const nodeKey = node.getKey()
  const { nodesCurrentlyHighlighting } = transformState
  if (nodesCurrentlyHighlighting.has(nodeKey)) {
    return
  }
  nodesCurrentlyHighlighting.add(nodeKey)
  if (!transformState.didTransform) {
    transformState.didTransform = true
    $onUpdate(() => {
      transformState.didTransform = false
      nodesCurrentlyHighlighting.clear()
    })
  }

  // Diff and splice only the changed children while retaining selection.
  $updateAndRetainSelection(nodeKey, () => {
    const currentNode = $getNodeByKey(nodeKey)
    if (!$isCodeNode(currentNode) || !currentNode.isAttached()) {
      return false
    }

    const highlightNodes = $tokenizeCodeNode(currentNode, theme)
    const { from, to, nodesForReplacement } = getDiffRange(
      currentNode.getChildren(),
      highlightNodes,
    )
    if (from !== to || nodesForReplacement.length > 0) {
      currentNode.splice(from, to - from, nodesForReplacement)
      return true
    }

    return false
  })
}

// $textNodeTransform re-highlights CodeNode children and unwraps orphaned highlight nodes.
function $textNodeTransform(
  theme: Theme,
  transformState: TransformState,
  node: TextNode,
): void {
  const parentNode = node.getParent()
  if ($isCodeNode(parentNode)) {
    $codeNodeTransform(theme, transformState, parentNode)
  } else if ($isCodeHighlightNode(node)) {
    node.replace($createTextNode(node.__text))
  }
}

/**
 * registerCodeHighlighting attaches synchronous @s4wave/code syntax highlighting,
 * gutter updates, and code indentation handlers to a Lexical editor.
 */
export function registerCodeHighlighting(
  editor: LexicalEditor,
  theme: Theme = spectrum,
): () => void {
  // Ensure the editor has registered the required @lexical/code-core nodes.
  if (!editor.hasNodes([CodeNode, CodeHighlightNode])) {
    throw new Error(
      'CodeHighlightPlugin: CodeNode or CodeHighlightNode not registered on editor',
    )
  }

  // Register gutter, transforms, and indentation handlers under one teardown callback.
  const transformState: TransformState = {
    didTransform: false,
    nodesCurrentlyHighlighting: new Set(),
  }
  return mergeRegister(
    registerCodeGutter(editor),
    editor.registerNodeTransform(CodeNode, (node) =>
      $codeNodeTransform(theme, transformState, node),
    ),
    editor.registerNodeTransform(TextNode, (node) =>
      $textNodeTransform(theme, transformState, node),
    ),
    editor.registerNodeTransform(CodeHighlightNode, (node) =>
      $textNodeTransform(theme, transformState, node),
    ),
    registerCodeIndentation(editor),
  )
}
