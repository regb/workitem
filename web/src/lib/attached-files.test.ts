import { describe, expect, it } from 'vitest'
import { fileName, withFiles } from './attached-files'

describe('attached files', () => {
  it('makes plain attachment names', () => {
    expect(fileName('report.pdf')).toBe('report.pdf')
    expect(fileName('.env')).toBe('env')
    expect(fileName('a/b\\c.txt')).toBe('a_b_c.txt')
    expect(fileName('...')).toBe('file')
  })

  it('names the files after the text', () => {
    expect(withFiles('hi', [])).toBe('hi')
    expect(withFiles('', ['a.txt'])).toBe('Attached to this item: `a.txt`. Read it with `wi attachment cat NAME`.')
    expect(withFiles('hi', ['a.txt', 'b.zip'])).toBe('hi\n\nAttached to this item: `a.txt`, `b.zip`. Read them with `wi attachment cat NAME`.')
  })
})
