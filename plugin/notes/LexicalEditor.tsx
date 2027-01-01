import { useCallback, useMemo } from 'react'
import { LexicalComposer } from '@lexical/react/LexicalComposer'
import { RichTextPlugin } from '@lexical/react/LexicalRichTextPlugin'
import { ContentEditable } from '@lexical/react/LexicalContentEditable'
import { HistoryPlugin } from '@lexical/react/LexicalHistoryPlugin'
import { ListPlugin } from '@lexical/react/LexicalListPlugin'
import { CheckListPlugin } from '@lexical/react/LexicalCheckListPlugin'
import { LinkPlugin } from '@lexical/react/LexicalLinkPlugin'
import { MarkdownShortcutPlugin } from '@lexical/react/LexicalMarkdownShortcutPlugin'
import { TablePlugin } from '@lexical/react/LexicalTablePlugin'
import { HorizontalRulePlugin } from '@lexical/react/LexicalHorizontalRulePlugin'
import { LexicalErrorBoundary } from '@lexical/react/LexicalErrorBoundary'
import { HeadingNode, QuoteNode } from '@lexical/rich-text'
import { CodeNode, CodeHighlightNode } from '@lexical/code'
import { LinkNode, AutoLinkNode } from '@lexical/link'
import { ListNode, ListItemNode } from '@lexical/list'
import { HorizontalRuleNode } from '@lexical/react/LexicalHorizontalRuleNode'
import { TableNode, TableCellNode, TableRowNode } from '@lexical/table'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'

import { FocusContextProvider } from '@s4wave/web/command/FocusContext.js'
import { safeHref } from '@s4wave/web/ui/safe-href.js'

import editorTheme from './editor/theme.js'
import { SpacewaveEmbedNode } from './editor/SpacewaveEmbedNode.js'
import ToolbarPlugin from './editor/ToolbarPlugin.js'
import FloatingToolbarPlugin from './editor/FloatingToolbarPlugin.js'
import SlashCommandPlugin from './editor/SlashCommandPlugin.js'
import TabIndentPlugin from './editor/TabIndentPlugin.js'
import CodeHighlightPlugin from './editor/CodeHighlightPlugin.js'
import LoadPlugin from './editor/LoadPlugin.js'
import {
  $exportNote,
  $importNote,
  NOTE_TRANSFORMERS,
} from './editor/note-markdown.js'
import SavePlugin from './editor/SavePlugin.js'
import EditorCommandsPlugin from './editor/EditorCommandsPlugin.js'
import type { NoteFileFormat } from './note-files.js'

// validateLinkUrl reports whether the editor may link text to url.
function validateLinkUrl(url: string): boolean {
  return safeHref(url) !== '#'
}

const EDITOR_NODES = [
  HeadingNode,
  QuoteNode,
  CodeNode,
  CodeHighlightNode,
  LinkNode,
  AutoLinkNode,
  ListNode,
  ListItemNode,
  HorizontalRuleNode,
  SpacewaveEmbedNode,
  TableNode,
  TableCellNode,
  TableRowNode,
]

interface LexicalEditorProps {
  content: string
  format: NoteFileFormat
  onSave: (content: string) => void | Promise<void>
  // onDraftChange takes the unsaved text, or null when the editor matches the
  // file again.
  onDraftChange?: (content: string | null) => void
  onDirty?: () => void
  composerKey?: string
  // load changes when the open editor must show content in place of its text.
  load?: number
}

// LexicalEditor is the WYSIWYG note editor using Lexical.
// The source file text is imported on mount and on a new load, and exported on
// save.
function LexicalEditor({
  content,
  format,
  onSave,
  onDraftChange,
  onDirty,
  composerKey,
  load = 0,
}: LexicalEditorProps) {
  // Remount the composer when the source changes externally.
  // The key ensures a fresh Lexical instance.
  const key = composerKey ?? `${format}:${content}`

  const handleSave = useCallback((body: string) => onSave(body), [onSave])

  const initialConfig = useMemo(
    () => ({
      namespace: 'SpacewaveNotes',
      nodes: EDITOR_NODES,
      theme: editorTheme,
      onError: (error: Error) => console.error('[LexicalEditor]', error),
      editorState: () => $importNote(content),
    }),
    [content],
  )

  return (
    <LexicalComposer key={key} initialConfig={initialConfig}>
      <ToolbarPlugin />
      <FocusContextProvider
        focusContext={CommandFocusContext.EDITOR}
        className="relative flex-1 overflow-auto"
      >
        <RichTextPlugin
          contentEditable={
            <ContentEditable
              aria-label="Note editor"
              className="text-editor-foreground text-ui focus-visible:ring-brand min-h-full p-4 outline-none focus-visible:ring-2 focus-visible:ring-inset"
            />
          }
          ErrorBoundary={LexicalErrorBoundary}
        />
        <HistoryPlugin />
        <ListPlugin />
        <CheckListPlugin />
        <LinkPlugin validateUrl={validateLinkUrl} />
        <TablePlugin />
        <HorizontalRulePlugin />
        {format === 'markdown' && (
          <MarkdownShortcutPlugin transformers={NOTE_TRANSFORMERS} />
        )}
        <TabIndentPlugin />
        <CodeHighlightPlugin />
        <FloatingToolbarPlugin />
        <SlashCommandPlugin />
        <EditorCommandsPlugin />
        <SavePlugin
          savedContent={content}
          exportString={$exportNote}
          onSave={handleSave}
          onDraftChange={onDraftChange}
          onDirty={onDirty}
        />
        <LoadPlugin load={load} content={content} />
      </FocusContextProvider>
    </LexicalComposer>
  )
}

export default LexicalEditor
