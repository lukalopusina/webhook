export function fmtMs(v: number | undefined | null): string {
  if (v == null || Number.isNaN(v)) return '–'
  if (v >= 1000) return `${(v / 1000).toFixed(2)} s`
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ms`
}

export function fmtMoney(cents: number, currency: string): string {
  return new Intl.NumberFormat('en-US', { style: 'currency', currency }).format(cents / 100)
}

export function fmtTime(iso: string | null | undefined): string {
  if (!iso) return '–'
  const d = new Date(iso)
  return d.toLocaleTimeString('en-GB', { hour12: false }) + '.' + String(d.getMilliseconds()).padStart(3, '0')
}

/** Local date and time, as in 2026-12-30 11:49:08.123. */
export function fmtDateTime(iso: string): string {
  const d = new Date(iso)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${fmtTime(iso)}`
}

export function slugify(s: string): string {
  return s.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '')
}

export function shortId(id: string): string {
  const [prefix, rest] = id.split('_')
  return rest ? `${prefix}_…${rest.slice(-6)}` : id
}
