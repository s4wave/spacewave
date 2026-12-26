import { cn } from '@s4wave/web/style/utils.js'
import AnimatedLogo from '@s4wave/app/landing/AnimatedLogo.js'

// SetupPageLayoutProps configures the shared setup page layout.
export interface SetupPageLayoutProps {
  title: string
  subtitle?: string
  maxWidth?: string
  topLeft?: React.ReactNode
  showHeader?: boolean
  children: React.ReactNode
}

// SetupPageLayout renders the shared outer layout for setup pages.
export function SetupPageLayout({
  title,
  subtitle,
  maxWidth = 'max-w-md',
  topLeft,
  showHeader = true,
  children,
}: SetupPageLayoutProps) {
  return (
    <div className="bg-background-landing relative flex flex-1 flex-col items-center overflow-y-auto p-4 outline-none sm:p-6 md:p-10">
      {topLeft && <div className="absolute top-4 left-4 z-20">{topLeft}</div>}
      {/* Auto margins center a short page and let a tall one scroll from its top. */}
      <div
        className={cn(
          'relative z-10 my-auto flex w-full flex-col gap-6',
          maxWidth,
        )}
      >
        {showHeader && (
          <div className="flex flex-col items-center gap-2">
            <AnimatedLogo followMouse={false} />
            <h1 className="text-xl font-semibold tracking-wide">{title}</h1>
            {subtitle && (
              <p className="text-foreground-alt text-sm">{subtitle}</p>
            )}
          </div>
        )}
        {children}
      </div>
    </div>
  )
}
