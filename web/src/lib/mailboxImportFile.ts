import { unzipSync } from 'fflate'
import Papa from 'papaparse'
import type { ImportRow } from './mailboxNames'

export const MAX_FILE_BYTES = 5 * 1024 * 1024
const maxRows = 50000
const sizeError = '文件过大，请拆分为每个文件不超过 5 MB、每张表不超过 50000 行。'

export interface NameSheet {
  name: string
  rows: ImportRow[]
  error?: string
}

function addRow(rows: ImportRow[], line: number, cells: string[]) {
  if (cells.slice(2).some(s => s.trim())) throw new Error('第 ' + line + ' 行超过两列，请只保留邮箱名或用于组合的两列。')
  const a = cells[0]?.trim() ?? ''
  const b = cells[1]?.trim() ?? ''
  if (!a && !b) return
  if (rows.length >= maxRows) throw new Error(sizeError)
  rows.push({ line, a, b })
}

function textRows(bytes: Uint8Array, csv: boolean): ImportRow[] {
  let text: string
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    text = new TextDecoder('gb18030', { fatal: true }).decode(bytes)
  }
  if (text.includes('\0')) throw new Error('请使用 UTF-8 或 GBK 编码的文本。')
  const rows: ImportRow[] = []
  const first = text.split(/\r?\n/, 1)[0]
  const delimiter = first.includes('\t') ? '\t' : first.includes(';') ? ';' : ','
  if (!csv && !/[,\t;]/.test(first)) {
    // A space-separated TXT template may be filled by pasting tabular data.
    for (const [i, line] of text.split(/\r\n?|\n/).entries()) {
      const cells = /[,\t;]/.test(line) ? line.split(/[,\t;]/) : line.trim().split(/\s+/)
      addRow(rows, i + 1, cells)
    }
  } else {
    let line = 0
    Papa.parse<string[]>(text, {
      delimiter,
      step({ data, errors }) {
        line++
        if (errors.length) throw new Error('第 ' + line + ' 行引号或分隔符有误。')
        addRow(rows, line, data)
      },
    })
  }
  return rows
}

function xml(bytes?: Uint8Array) {
  if (!bytes) throw new Error('缺少工作簿数据，请另存为 .xlsx 后重试。')
  const data = new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  if (/<!DOCTYPE|<!ENTITY/i.test(data)) throw new Error('不支持带 XML 文档类型声明的工作簿。')
  const doc = new DOMParser().parseFromString(data, 'application/xml')
  if (doc.getElementsByTagName('parsererror').length) throw new Error('工作簿格式错误，请重新保存。')
  return doc
}

function tags(root: Document | Element, name: string) {
  return Array.from(root.getElementsByTagNameNS('*', name))
}

function richText(root: Element) {
  return tags(root, 't').map(node => node.textContent ?? '').join('')
}

function excelRows(doc: Document, shared: string[], formats: string[]) {
  const rows: ImportRow[] = []
  for (const row of tags(doc, 'row')) {
    const line = Number(row.getAttribute('r')) || rows.length + 1
    const cells: string[] = []
    for (const cell of tags(row, 'c')) {
      if (tags(cell, 'f').length) throw new Error('第 ' + line + ' 行含公式，请粘贴为值后导入。')
      const ref = cell.getAttribute('r')?.replace(/\d+$/, '')
      const index = ref === 'A' ? 0 : ref === 'B' ? 1 : ref ? 2 : cells.length
      const type = cell.getAttribute('t')
      const raw = tags(cell, 'v')[0]?.textContent ?? ''
      if (type === 'inlineStr') cells[index] = richText(cell)
      else if (!raw) continue
      else if (type === 's') {
        const text = shared[Number(raw)]
        if (text == null) throw new Error('第 ' + line + ' 行引用了不存在的字符串。')
        cells[index] = text
      } else if (type === 'str') cells[index] = raw
      else if ((!type || type === 'n') && /^\d{1,15}$/.test(raw)) {
        const fmt = formats[Number(cell.getAttribute('s'))]
        if (fmt && !/^0{1,64}$/.test(fmt)) throw new Error('第 ' + line + ' 行的数字格式不支持，请改成文本。')
        cells[index] = raw.padStart(fmt?.length ?? 0, '0')
      } else throw new Error('第 ' + line + ' 行包含非文本或非整数值，请改成文本。')
      if (index > 1 && cells[index]?.trim()) throw new Error('第 ' + line + ' 行超过两列，请只保留 A、B 两列。')
    }
    addRow(rows, line, cells)
  }
  return rows
}

function workbook(bytes: Uint8Array): NameSheet[] {
  let remaining = 16 * 1024 * 1024
  const accepted = new Set<string>()
  const files = unzipSync(bytes, { filter: entry => {
    if (!/^xl\/(workbook\.xml|_rels\/workbook\.xml\.rels|sharedStrings\.xml|styles\.xml|worksheets\/sheet\d+\.xml)$/.test(entry.name)) return false
    remaining -= Math.max(entry.originalSize, entry.size)
    if (remaining < 0 || accepted.size >= 36 || accepted.has(entry.name)) throw new Error('工作簿过大或存在重复文件，请拆分后重试。')
    accepted.add(entry.name)
    return true
  } })
  const links = new Map(tags(xml(files['xl/_rels/workbook.xml.rels']), 'Relationship')
    .map(r => [r.getAttribute('Id'), r.getAttribute('Target') ?? '']))
  const shared = files['xl/sharedStrings.xml'] ? tags(xml(files['xl/sharedStrings.xml']), 'si').map(richText) : []
  const formats: string[] = []
  if (files['xl/styles.xml']) {
    const styles = xml(files['xl/styles.xml'])
    const codes = new Map(tags(styles, 'numFmt').map(fmt => [fmt.getAttribute('numFmtId'), fmt.getAttribute('formatCode') ?? '']))
    const xfs = tags(styles, 'cellXfs')[0]
    for (const xf of xfs ? tags(xfs, 'xf') : []) {
      const id = xf.getAttribute('numFmtId') ?? '0'
      formats.push(['0', '1', '49'].includes(id) ? '' : codes.get(id) ?? 'unsupported')
    }
  }
  const sheets: NameSheet[] = []
  for (const sheet of tags(xml(files['xl/workbook.xml']), 'sheet')) {
    if (['hidden', 'veryHidden'].includes(sheet.getAttribute('state') ?? '')) continue
    const id = Array.from(sheet.attributes).find(a => a.localName === 'id')?.value
    const target = id && links.get(id)
    if (!target) continue
    const path = target.startsWith('/') ? target.slice(1) : 'xl/' + target
    if (!/^xl\/worksheets\/sheet\d+\.xml$/.test(path)) continue
    const name = sheet.getAttribute('name') || 'Sheet' + (sheets.length + 1)
    try {
      sheets.push({ name, rows: excelRows(xml(files[path]), shared, formats) })
    } catch (err) {
      sheets.push({ name, rows: [], error: err instanceof Error ? err.message : '工作表解析失败。' })
    }
  }
  if (!sheets.length) throw new Error('没有可读取的工作表。')
  return sheets
}

export async function readNameFile(file: File): Promise<NameSheet[]> {
  if (file.size > MAX_FILE_BYTES) throw new Error(sizeError)
  if (!file.size) throw new Error('文件为空。')
  const ext = file.name.split('.').at(-1)?.toLowerCase()
  if (!ext || !['xlsx', 'csv', 'txt'].includes(ext)) throw new Error('请选择 .xlsx、.csv 或 .txt 文件。')
  const bytes = await new Promise<Uint8Array>((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(new Error('文件读取失败。'))
    reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer))
    reader.readAsArrayBuffer(file)
  })
  try {
    return ext === 'xlsx' ? workbook(bytes) : [{ name: file.name, rows: textRows(bytes, ext === 'csv') }]
  } catch (error) {
    if (error instanceof Error && /[\u4e00-\u9fff]/.test(error.message)) throw error
    throw new Error('无法解析文件，请检查格式及编码，或另存为 UTF-8 CSV。')
  }
}
