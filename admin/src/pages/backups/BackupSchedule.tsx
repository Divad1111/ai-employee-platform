export type BackupSchedule =
  | { preset: 'daily_02' | 'daily_04' }
  | { preset: 'weekly' | 'monthly'; day: number; time: string }
  | { preset: 'custom'; expression: string }

const weekdays = ['周日', '周一', '周二', '周三', '周四', '周五', '周六']

export function scheduleCron(schedule: BackupSchedule): string {
  switch (schedule.preset) {
    case 'daily_02': return '0 2 * * *'
    case 'daily_04': return '0 4 * * *'
    case 'custom': return schedule.expression
    default: {
      if (!schedule.time) return ''
      const [hour, minute] = schedule.time.split(':').map(Number)
      const days = schedule.preset === 'weekly' ? `* * ${schedule.day}` : `${schedule.day} * *`
      return `${minute} ${hour} ${days}`
    }
  }
}

export function parseSchedule(expression: string): BackupSchedule {
  if (expression === '0 2 * * *') return { preset: 'daily_02' }
  if (expression === '0 4 * * *') return { preset: 'daily_04' }

  // 只回填单个日期和时间，范围、列表等复杂规则保留原始表达式。
  const fields = expression.trim().split(/\s+/)
  const [minute, hour, date, month, weekday] = fields
  if (fields.length === 5 && month === '*' && /^[0-5]?\d$/.test(minute) && /^([01]?\d|2[0-3])$/.test(hour)) {
    const time = `${hour.padStart(2, '0')}:${minute.padStart(2, '0')}`
    if (date === '*' && /^[0-6]$/.test(weekday)) return { preset: 'weekly', day: Number(weekday), time }
    if (weekday === '*' && /^(0?[1-9]|[12]\d|3[01])$/.test(date)) return { preset: 'monthly', day: Number(date), time }
  }
  return { preset: 'custom', expression }
}

export function BackupScheduleField({ value, onChange }: {
  value: BackupSchedule
  onChange: (schedule: BackupSchedule) => void
}) {
  const recurring = value.preset === 'weekly' || value.preset === 'monthly'
  function changePreset(preset: string) {
    if (preset === 'weekly' || preset === 'monthly') {
      // 每周沿用原来的周日凌晨 03:00，切换周/月时保留已选时间。
      const time = recurring ? value.time : '03:00'
      onChange({ preset, day: preset === 'weekly' ? 0 : 1, time })
    } else if (preset === 'daily_02' || preset === 'daily_04') {
      onChange({ preset })
    } else {
      onChange({ preset: 'custom', expression: scheduleCron(value) })
    }
  }

  return (
    <div>
      <label className="form-label" htmlFor="backup-schedule">执行计划 (Schedule)</label>
      <div style={{ display: 'grid', gridTemplateColumns: recurring ? '1fr 1fr 1fr' : '1fr 1fr', gap: '0.8rem' }}>
        <select id="backup-schedule" className="select" value={value.preset} onChange={e => changePreset(e.target.value)}>
          <option value="daily_02">每天凌晨 02:00</option>
          <option value="daily_04">每天凌晨 04:00</option>
          <option value="weekly">每周</option>
          <option value="monthly">每月</option>
          <option value="custom">自定义 Cron 表达式</option>
        </select>
        {recurring ? (
          <>
            <select
              className="select"
              aria-label={value.preset === 'weekly' ? '星期' : '每月日期'}
              value={value.day}
              onChange={e => onChange({ ...value, day: Number(e.target.value) })}
            >
              {value.preset === 'weekly'
                ? weekdays.map((label, day) => <option key={day} value={day}>{label}</option>)
                : Array.from({ length: 31 }, (_, i) => <option key={i + 1} value={i + 1}>{i + 1} 日</option>)}
            </select>
            <input
              type="time"
              className="input"
              aria-label="执行时间"
              value={value.time}
              onChange={e => onChange({ ...value, time: e.target.value })}
              required
            />
          </>
        ) : (
          <input
            type="text"
            className="input"
            aria-label="Cron 表达式"
            style={{ fontFamily: 'var(--font-mono)' }}
            placeholder="Cron (分 时 日 月 周)"
            value={scheduleCron(value)}
            onChange={e => onChange({ preset: 'custom', expression: e.target.value })}
            required
          />
        )}
      </div>
      {value.preset === 'monthly' && value.day > 28 && (
        <small style={{ color: 'var(--text-muted)' }}>当月没有 {value.day} 日时，将跳过该月的备份。</small>
      )}
    </div>
  )
}
