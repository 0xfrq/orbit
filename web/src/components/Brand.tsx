export function OrbitMark({ className = "h-7 w-7" }: { className?: string }) {
  return (
    <svg className={className} viewBox="0 0 32 32" fill="none" aria-hidden="true">
      <circle cx="16" cy="16" r="5.2" fill="#22d3ee" />
      <ellipse cx="16" cy="16" rx="13" ry="5.4" transform="rotate(-28 16 16)" stroke="#22d3ee" strokeOpacity="0.65" strokeWidth="1.4" />
      <circle cx="26.4" cy="9.6" r="1.8" fill="#e2e8f0" />
    </svg>
  );
}

export function Brand({ compact = false }: { compact?: boolean }) {
  return (
    <div className="flex items-center gap-2.5">
      <OrbitMark />
      {!compact && (
        <div className="leading-tight">
          <div className="font-display text-[15px] font-semibold tracking-tight text-white">Orbit</div>
          <div className="text-[11px] font-medium tracking-wide text-cyan-200">Ship code</div>
        </div>
      )}
    </div>
  );
}
