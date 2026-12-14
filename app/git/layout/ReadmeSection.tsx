import { LuBookOpen } from 'react-icons/lu'

import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'

// ReadmeSectionProps are props for the ReadmeSection component.
export interface ReadmeSectionProps {
  readmePath: string
  content: string | null
  loading: boolean
}

// ReadmeSection displays the README file content as raw preformatted text
// under a shared section heading naming the file. It stays hidden when the
// content fails to load, since the README is supplementary.
export function ReadmeSection({
  readmePath,
  content,
  loading,
}: ReadmeSectionProps) {
  if (loading || !content) return null

  const filename = readmePath.split('/').pop() ?? readmePath

  return (
    <section className="min-w-0">
      <ViewerSectionHeading icon={<LuBookOpen />} ruled={false}>
        <span className="min-w-0 truncate">{filename}</span>
      </ViewerSectionHeading>
      <div className="border-foreground/8 viewer-inset-x border-t py-2">
        <pre className="text-foreground overflow-auto font-mono text-xs break-words whitespace-pre-wrap">
          {content}
        </pre>
      </div>
    </section>
  )
}
