import * as React from 'react'
import { useComposedRefs } from '@radix-ui/react-compose-refs'
import * as DialogPrimitive from '@radix-ui/react-dialog'
import { LuX } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { useAppEnvironment } from '@s4wave/web/sdk/app/environment.js'

import { RememberOpener } from './RememberOpener.js'
import { returnFocus } from './return-focus.js'

function Dialog({
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Root>) {
  return <DialogPrimitive.Root data-slot="dialog" {...props} />
}

function DialogTrigger({
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Trigger>) {
  return <DialogPrimitive.Trigger data-slot="dialog-trigger" {...props} />
}

function DialogPortal({
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Portal>) {
  return <DialogPrimitive.Portal data-slot="dialog-portal" {...props} />
}

function DialogClose({
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Close>) {
  return <DialogPrimitive.Close data-slot="dialog-close" {...props} />
}

function DialogOverlay({
  className,
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Overlay>) {
  return (
    <DialogPrimitive.Overlay
      data-slot="dialog-overlay"
      className={cn(
        'data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 fixed inset-0 z-50 bg-black/50 backdrop-blur-sm',
        className,
      )}
      {...props}
    />
  )
}

function DialogContent({
  className,
  children,
  showCloseButton = true,
  variant,
  onCloseAutoFocus,
  ref,
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Content> & {
  showCloseButton?: boolean
  variant?: 'default' | 'compact' | 'editor' | 'panel'
}) {
  const environment = useAppEnvironment()
  const contentRef = React.useRef<HTMLDivElement>(null)
  const composedRef = useComposedRefs(ref, contentRef)
  // duration-200 times the enter and exit animation. transition-none keeps it
  // from also transitioning every property that changes on the content. The
  // close button is a 24px target whose icon sits where a 16px button at
  // top-4 right-4 would draw it.
  return (
    <DialogPortal data-slot="dialog-portal">
      <DialogOverlay />
      <DialogPrimitive.Content
        data-spacewave-app={environment.id || undefined}
        data-slot="dialog-content"
        className={cn(
          'bg-background data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-95 data-[state=open]:zoom-in-95 fixed top-[50%] left-[50%] z-50 grid w-full max-w-[calc(100%-2rem)] translate-x-[-50%] translate-y-[-50%] gap-4 rounded-lg border p-6 shadow-lg transition-none duration-200 sm:max-w-lg',
          variant === 'compact' && 'gap-0 p-0',
          variant === 'editor' &&
            'bg-background-card flex h-dvh w-screen max-w-none flex-col gap-0 overflow-hidden rounded-none border-0 p-0 sm:h-(--height-keybinding-editor) sm:w-(--width-command-editor) sm:!max-w-5xl sm:rounded-lg sm:border',
          variant === 'panel' &&
            'border-foreground/10 bg-background-get-started max-w-md overflow-hidden border p-0',
          className,
        )}
        {...props}
        ref={composedRef}
        onCloseAutoFocus={(event) => {
          onCloseAutoFocus?.(event)
          returnFocus(event)
        }}
      >
        <RememberOpener content={contentRef} />
        {children}
        {showCloseButton && (
          <DialogPrimitive.Close
            data-slot="dialog-close"
            className="ring-offset-background focus:ring-ring data-[state=open]:bg-accent data-[state=open]:text-muted-foreground absolute top-3 right-3 flex size-6 items-center justify-center rounded-xs opacity-70 transition-opacity hover:opacity-100 focus:ring-2 focus:ring-offset-2 focus:outline-hidden disabled:pointer-events-none [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4"
          >
            <LuX aria-hidden />
            <span className="sr-only">Close</span>
          </DialogPrimitive.Close>
        )}
      </DialogPrimitive.Content>
    </DialogPortal>
  )
}

function DialogHeader({
  className,
  variant,
  ...props
}: React.ComponentProps<'div'> & {
  variant?: 'default' | 'editor' | 'panel'
}) {
  return (
    <div
      data-slot="dialog-header"
      className={cn(
        'flex flex-col gap-2 text-center sm:text-left',
        variant === 'editor' &&
          'border-foreground/8 shrink-0 border-b px-4 py-3 pr-12 text-left sm:px-5 sm:py-4',
        variant === 'panel' &&
          'border-foreground/8 border-b px-6 py-5 text-left',
        className,
      )}
      {...props}
    />
  )
}

function DialogFooter({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="dialog-footer"
      className={cn(
        'flex flex-col-reverse gap-2 sm:flex-row sm:justify-end',
        className,
      )}
      {...props}
    />
  )
}

function DialogTitle({
  className,
  variant,
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Title> & {
  // wrapping is a title that carries a person's own text, such as a file name.
  variant?: 'default' | 'withIcon' | 'editor' | 'wrapping'
}) {
  return (
    <DialogPrimitive.Title
      data-slot="dialog-title"
      className={cn(
        'text-lg leading-none font-semibold',
        variant === 'withIcon' && 'flex items-center gap-2',
        variant === 'wrapping' && 'leading-snug break-words',
        variant === 'editor' &&
          'flex items-center gap-2 text-base font-semibold tracking-tight',
        className,
      )}
      {...props}
    />
  )
}

function DialogDescription({
  className,
  variant,
  ...props
}: React.ComponentProps<typeof DialogPrimitive.Description> & {
  variant?: 'default' | 'editor' | 'relaxed' | 'error'
}) {
  return (
    <DialogPrimitive.Description
      data-slot="dialog-description"
      className={cn(
        'text-muted-foreground text-sm',
        variant === 'editor' && 'text-foreground-alt/70 text-xs',
        variant === 'relaxed' && 'leading-relaxed',
        variant === 'error' && 'text-destructive',
        className,
      )}
      {...props}
    />
  )
}

export {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogOverlay,
  DialogPortal,
  DialogTitle,
  DialogTrigger,
}
