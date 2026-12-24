import { cn } from '@s4wave/web/style/utils.js'

// PasswordStrength rates a new password by its length.
export function PasswordStrength({ password }: { password: string }) {
  const strength =
    password.length === 0
      ? 0
      : password.length < 8
        ? 1
        : password.length < 12
          ? 2
          : 3
  const labels = ['', 'Weak', 'Fair', 'Strong']
  const colors = ['', 'bg-destructive', 'bg-yellow-500', 'bg-green-500']

  if (password.length === 0) return null

  return (
    <div className="space-y-1">
      <div className="bg-foreground/10 flex h-1 gap-0.5 overflow-hidden rounded-full">
        {[1, 2, 3].map((level) => (
          <div
            key={level}
            className={cn(
              'h-full flex-1 rounded-full transition-colors',
              level <= strength ? colors[strength] : 'bg-transparent',
            )}
          />
        ))}
      </div>
      <p className="text-foreground-alt/60 text-xs">{labels[strength]}</p>
    </div>
  )
}
