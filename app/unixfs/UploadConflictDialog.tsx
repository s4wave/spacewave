import { useState } from 'react'

import { CardButton } from '@s4wave/web/ui/CardButton.js'

import { FileDialog } from './FileDialog.js'
import { shortName } from './short-name.js'
import {
  answersFor,
  type UploadAnswer,
  type UploadManager,
  type UploadQuestion,
} from './useUploadManager.js'

// folderOf returns the display path of the folder an asking item writes to.
function folderOf(question: UploadQuestion): string {
  const { item } = question
  const cut = item.path.lastIndexOf('/')
  const sub = cut < 0 ? '' : item.path.slice(0, cut)
  const place = item.place.replace(/\/$/, '')
  if (!sub) return place || '/'
  return `${place}/${sub}`
}

// UploadConflictDialog asks what to do with a dropped file or folder whose
// name its folder already holds. It stays open until answered: closing it
// would leave the item neither sent nor skipped.
export function UploadConflictDialog({
  uploadManager,
}: {
  uploadManager: UploadManager
}) {
  const { question } = uploadManager
  if (!question) return null
  return (
    <UploadConflictQuestion
      key={question.item.id}
      question={question}
      onAnswer={uploadManager.answer}
    />
  )
}

const answerLabels: Record<UploadAnswer, string> = {
  skip: 'Skip',
  keep: 'Keep both',
  merge: 'Merge',
  replace: 'Replace',
}

function UploadConflictQuestion({
  question,
  onAnswer,
}: {
  question: UploadQuestion
  onAnswer: UploadManager['answer']
}) {
  const [all, setAll] = useState(false)
  const { item, others } = question
  const answers = answersFor(item)
  const holds = item.conflict?.holds ?? 'file'
  const folder = folderOf(question)
  const press = (choice: UploadAnswer) => onAnswer(item.id, choice, all)

  let title = `${shortName(item.name)} is taken`
  let description = `${folder} already has a ${holds} named ${item.name}. Keep both or skip yours.`
  if (answers.includes('replace')) {
    title = `Replace ${shortName(item.name)}?`
    description = `${folder} already has ${item.name}. Replace it, keep both, or skip yours.`
  } else if (answers.includes('merge')) {
    title = `Merge ${shortName(item.name)}?`
    description = `${folder} already has a folder named ${item.name}. Merge into it, keep both, or skip yours.`
  }

  return (
    <FileDialog
      title={title}
      description={{ children: description, className: 'break-words' }}
      actions={[...answers].reverse().map((choice, index, shown) => (
        <CardButton
          key={choice}
          rank={index === shown.length - 1 ? 'primary' : 'quiet'}
          label={answerLabels[choice]}
          onClick={() => press(choice)}
        />
      ))}
    >
      {others.length > 0 && (
        <label className="text-foreground flex cursor-pointer items-start gap-2 text-sm pointer-coarse:min-h-11 pointer-coarse:py-3">
          <input
            type="checkbox"
            checked={all}
            onChange={(event) => setAll(event.target.checked)}
            className="accent-brand focus-ring mt-0.5 size-4 shrink-0 rounded"
          />
          <span>
            Do the same for the other {others.length}{' '}
            {others.length === 1 ? 'name' : 'names'} already taken
          </span>
        </label>
      )}
    </FileDialog>
  )
}
