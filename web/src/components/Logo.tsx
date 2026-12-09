export default function Logo({ className = 'size-5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 32 32" className={className} aria-hidden>
      <defs>
        <linearGradient id="logo" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#818cf8" />
          <stop offset="1" stopColor="#a78bfa" />
        </linearGradient>
      </defs>
      <path d="M5 9h9m-9 7h9m-9 7h9" stroke="url(#logo)" strokeWidth="3" strokeLinecap="round" />
      <path
        d="M17 16h10m-4.5-4.5L27 16l-4.5 4.5"
        stroke="url(#logo)"
        strokeWidth="3"
        strokeLinecap="round"
        strokeLinejoin="round"
        fill="none"
      />
    </svg>
  )
}
