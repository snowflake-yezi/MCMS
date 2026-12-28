import { readFileSync } from 'node:fs'
import { expect, it } from 'vitest'
import { strToU8, zipSync } from 'fflate'
import { MAX_FILE_BYTES, readNameFile } from '../mailboxImportFile'
import { detectHeader, generateNames } from '../mailboxNames'

it.each(['xlsx', 'csv', 'txt'])('recognizes both blank %s templates without importing any example data', async ext => {
  for (const id of ['single', 'double']) {
    const fileName = 'mailbox-' + id + '.' + ext
    const bytes = readFileSync('public/templates/' + fileName)
    const [sheet] = await readNameFile(new File([Uint8Array.from(bytes)], fileName))
    expect(sheet.error).toBeUndefined()
    expect(sheet.rows).toEqual([{ line: 1, a: id === 'single' ? '邮箱名' : '英文名', b: id === 'single' ? '' : '数字' }])
    expect(detectHeader(sheet.rows)).toBe(true)
    expect(() => generateNames(sheet.rows, id === 'single' ? 'single' : 'pairs', true, '', '')).toThrow('只有表头')
    if (ext === 'txt' && id === 'double') {
      const [filled] = await readNameFile(new File([Uint8Array.from(bytes), 'alice\t01\nbob,02\nsam 03'], fileName))
      expect(generateNames(filled.rows, 'pairs', true, '', '').names).toEqual(['alice01', 'bob02', 'sam03'])
    }
  }
})

function sheetFile() {
  const xml = {
    'xl/workbook.xml': '<workbook xmlns:r="rels"><sheets><sheet name="名单" r:id="b"/><sheet r:id="a" name="公式"/><sheet name="隐藏" r:id="a" state="hidden"/></sheets></workbook>',
    'xl/_rels/workbook.xml.rels': '<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/><Relationship Id="b" Target="/xl/worksheets/sheet2.xml"/></Relationships>',
    'xl/sharedStrings.xml': '<sst><si><t>英文</t></si><si><t>数字</t></si><si><r><t>Ali</t></r><r><t>ce</t></r></si></sst>',
    'xl/styles.xml': '<styleSheet><numFmts><numFmt numFmtId="165" formatCode="0000"/></numFmts><cellXfs><xf numFmtId="0"/><xf numFmtId="165"/></cellXfs></styleSheet>',
    'xl/worksheets/sheet1.xml': '<worksheet><row r="12"><c r="A12"><f>1+2</f><v>3</v></c></row></worksheet>',
    'xl/worksheets/sheet2.xml': '<worksheet><sheetData>' +
      '<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>' +
      '<row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2" s="1"><v>72</v></c></row>' +
      '<row r="5"><c r="A5" t="inlineStr"><is><t> Bob </t></is></c><c r="B5" t="n"><v>1208</v></c></row>' +
      '</sheetData></worksheet>',
  }
  const bytes = zipSync(Object.fromEntries(Object.entries(xml).map(([key, data]) => [key, Uint8Array.from(strToU8(data))])))
  return new File([Uint8Array.from(bytes)], 'names.XLSX')
}

it('uses visible sheets in workbook order, preserves padded digits and blocks formulas', async () => {
  const book = await readNameFile(sheetFile())
  expect(book.map(sheet => sheet.name)).toEqual(['名单', '公式'])
  expect(book[1].error).toMatch(/第 12 行含公式/)
  expect(detectHeader(book[0].rows)).toBe(true)
  expect(generateNames(book[0].rows, 'pairs', true, '', '').names).toEqual(['alice0072', 'bob1208'])
  expect(generateNames(book[0].rows, 'cross', true, 'x', '.').names).toEqual(['xalice.0072', 'xalice.1208', 'xbob.0072', 'xbob.1208'])
})

it('supports quoted CSV, BOM, whitespace TXT, empty cells and case-insensitive deduplication', async () => {
  const [csv] = await readNameFile(new File(['\ufeff英文,数字\r\n"A",01\r\na,02\r\n,02\r\nB,\r\n'], 'names.csv'))
  expect(detectHeader(csv.rows)).toBe(true)
  expect(generateNames(csv.rows, 'cross', true, '', '')).toMatchObject({ names: ['a01', 'a02', 'b01', 'b02'], repeated: 2 })
  expect(() => generateNames(csv.rows, 'pairs', true, '', '')).toThrow('第 4 行')
  const [txt] = await readNameFile(new File([' Alice    01\nALICE  02\n\nBob  02'], 'names.txt'))
  expect(detectHeader(txt.rows)).toBe(false)
  expect(generateNames(txt.rows, 'single', false, 'abc', '')).toMatchObject({ names: ['abcalice', 'abcbob'], repeated: 1 })
  expect(generateNames(txt.rows, 'pairs', false, '', '_').names).toEqual(['alice_01', 'alice_02', 'bob_02'])
})

it('rejects unwanted columns, malformed files and invalid mailbox names instead of guessing', async () => {
  await expect(readNameFile(new File(['alice,123,other'], 'bad.csv'))).rejects.toThrow('超过两列')
  await expect(readNameFile(new File(['bad'], 'bad.xlsx'))).rejects.toThrow()
  await expect(readNameFile(new File(['bad'], 'bad.xls'))).rejects.toThrow('请选择')
  await expect(readNameFile(new File([new Uint8Array(MAX_FILE_BYTES + 1)], 'big.txt'))).rejects.toThrow('文件过大')
  for (const a of ['a@x.test', '=a', 'a..b', '.a', 'a.', 'a'.repeat(65)]) {
    expect(() => generateNames([{ line: 7, a, b: '' }], 'single', false, '', '')).toThrow('第 7 行')
  }
  expect(() => generateNames([{ line: 1, a: 'alice', b: '' }], 'single', false, 'a'.repeat(17), '')).toThrow('前缀')
})

it('keeps a deterministic range across batches and bounds the Cartesian product', () => {
  const rows = Array.from({ length: 501 }, (_, i) => ({ line: i + 1, a: 'user' + i, b: String(i) }))
  const planned = generateNames(rows.slice(0, 270).map((r, i) => ({ ...r, b: String(i % 268) })), 'cross', false, '', '-')
  expect(planned.names).toHaveLength(72360)
  expect(planned.names[5000]).toEqual('user18-176')
  expect(() => generateNames(rows, 'cross', false, '', '')).toThrow('超过 25 万')
  const overlap = [{ line: 1, a: 'a', b: 'bc' }, { line: 2, a: 'ab', b: 'c' }]
  expect(generateNames(overlap, 'cross', false, '', '').names).toEqual(['abc', 'ac', 'abbc'])
})
