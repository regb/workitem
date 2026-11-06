import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

// Rows stay separate while editing so duplicate names cannot silently overwrite values.
export type VariableRow = { name: string; value: string }
export const variableRows = (values: Record<string, string> = {}): VariableRow[] => Object.entries(values).map(([name, value]) => ({ name, value }))
export const validVariables = (rows: VariableRow[]) => rows.every(row => !!row.name.trim() && row.name === row.name.trim() && !['repo', 'date', 'time', 'datetime', 'weekday'].includes(row.name) && !row.name.startsWith('item.') && !row.name.startsWith('target.')) && new Set(rows.map(row => row.name)).size === rows.length
export const variableMap = (rows: VariableRow[]) => Object.fromEntries(rows.map(row => [row.name, row.value]))

export function TemplateVariables({ rows, onChange, disabled }: { rows: VariableRow[]; onChange: (rows: VariableRow[]) => void; disabled?: boolean }) {
  return (
    <fieldset className="flex flex-col gap-2" disabled={disabled}>
      <legend className="mb-1 text-sm">Variables</legend>
      {rows.map((row, index) => (
        <div key={index} className="flex gap-2">
          <Input aria-label={`Variable ${index + 1} name`} placeholder="name" value={row.name} onChange={event => onChange(rows.map((entry, at) => at === index ? { ...entry, name: event.target.value } : entry))} />
          <Input aria-label={`Variable ${index + 1} value`} placeholder="value" value={row.value} onChange={event => onChange(rows.map((entry, at) => at === index ? { ...entry, value: event.target.value } : entry))} />
          <Button type="button" variant="ghost" size="sm" aria-label={`Remove variable ${index + 1}`} onClick={() => onChange(rows.filter((_, at) => at !== index))}>Remove</Button>
        </div>
      ))}
      {!validVariables(rows) && <p role="alert" className="text-xs text-destructive">Use unique, nonblank names without surrounding spaces. Common variables and item.* or target.* names are reserved.</p>}
      <Button type="button" variant="outline" size="sm" className="w-fit" onClick={() => onChange([...rows, { name: '', value: '' }])}>Add variable</Button>
    </fieldset>
  )
}
