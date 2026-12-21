export function formatJobLimit(seconds: number) {
  if (!seconds) return '不限总时长'
  if (seconds % 3600 === 0) return `${seconds / 3600} 小时`
  if (seconds % 60 === 0) return `${seconds / 60} 分钟`
  return `${seconds} 秒`
}

type Props = {
  value: string
  onChange: (value: string) => void
  compact?: boolean
}

export function JobTimeoutField({ value, onChange, compact }: Props) {
  return (
    <label>
      最长执行时间（秒）
      <input
        type="number"
        min={0}
        max={2147483647}
        step={1}
        placeholder="0 表示不限"
        value={value}
        onChange={(event) => onChange(event.target.value)}
        style={compact ? { width: 128 } : undefined}
      />
      {!compact && <small className="muted">留空或填 0 不限总时长。连续 30 分钟无进展会超时，等待确认期间暂停无进展计时。</small>}
    </label>
  )
}
