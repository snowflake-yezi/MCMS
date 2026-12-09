import { forwardRef, type ButtonHTMLAttributes } from 'react'
import { Loader2 } from 'lucide-react'
import { cn } from '../../lib/cn'

export type ButtonVariant = 'primary' | 'secondary' | 'outline' | 'ghost' | 'danger'
export type ButtonSize = 'xs' | 'sm' | 'md' | 'icon'

interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant
  size?: ButtonSize
  loading?: boolean
}

const variantClasses: Record<ButtonVariant, string> = {
  primary:
    'bg-indigo-600 text-white border border-indigo-500/80 shadow-[0_1px_2px_rgba(79,70,229,0.28),inset_0_1px_0_rgba(255,255,255,0.18)] hover:bg-indigo-500 active:bg-indigo-700 focus-visible:ring-indigo-500/40 dark:bg-indigo-500 dark:border-indigo-400/30 dark:hover:bg-indigo-400',
  secondary:
    'bg-zinc-900 text-white border border-zinc-800 shadow-[0_1px_2px_rgba(0,0,0,0.16),inset_0_1px_0_rgba(255,255,255,0.1)] hover:bg-zinc-800 focus-visible:ring-zinc-500/40 dark:bg-zinc-100 dark:text-zinc-950 dark:border-white/20 dark:hover:bg-white',
  outline:
    'bg-white text-zinc-700 border border-zinc-200/90 shadow-[0_1px_2px_rgba(9,9,11,0.03)] hover:bg-zinc-50 hover:text-zinc-950 hover:border-zinc-300 focus-visible:ring-indigo-500/30 dark:bg-white/[0.03] dark:text-zinc-200 dark:border-white/[0.1] dark:shadow-none dark:hover:bg-white/[0.07] dark:hover:text-white dark:hover:border-white/[0.16]',
  ghost:
    'bg-transparent text-zinc-600 border border-transparent hover:bg-zinc-100/90 hover:text-zinc-950 focus-visible:ring-indigo-500/30 dark:text-zinc-400 dark:hover:bg-white/[0.06] dark:hover:text-zinc-100',
  danger:
    'bg-rose-600 text-white border border-rose-500/80 shadow-[0_1px_2px_rgba(225,29,72,0.25),inset_0_1px_0_rgba(255,255,255,0.16)] hover:bg-rose-500 active:bg-rose-700 focus-visible:ring-rose-500/40',
}

const sizeClasses: Record<ButtonSize, string> = {
  xs: 'h-7 px-2.5 text-xs gap-1.5 rounded-lg',
  sm: 'h-8 px-3 text-xs gap-1.5 rounded-lg',
  md: 'h-9 px-3.5 text-[13px] gap-2 rounded-lg',
  icon: 'h-8 w-8 p-0 rounded-lg',
}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(
  ({ className, variant = 'primary', size = 'md', loading, disabled, children, type = 'button', ...props }, ref) => (
    <button
      ref={ref}
      type={type}
      disabled={disabled || loading}
      className={cn(
        'inline-flex items-center justify-center font-medium transition-all duration-150 cursor-pointer select-none whitespace-nowrap active:scale-[0.985]',
        'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-offset-1 dark:focus-visible:ring-offset-[#06070a]',
        'disabled:opacity-50 disabled:pointer-events-none',
        variantClasses[variant],
        sizeClasses[size],
        className,
      )}
      {...props}
    >
      {loading && <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />}
      {children}
    </button>
  ),
)
Button.displayName = 'Button'
