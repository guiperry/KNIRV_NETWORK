/**
 * T-1015 test sub-piece (t35): failure paths the author's HomeGroundReach test lacks.
 * Additive only: does not modify HomeGroundReach.test.ts.
 *
 * Gaps covered:
 *  - transitive chain: Home-like file -> intermediate file -> simulated module must be flagged
 *  - re-export: `export { X } from <simulated>` is a static edge and must be flagged
 *  - type-only re-export `export type { X } from <simulated>` must NOT be flagged
 *  - bare package specifiers are ignored by the walker (no resolution, no throw)
 */
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import * as ts from 'typescript';

const SRC = path.resolve(__dirname, '../../../../src');
const SIMULATED = /[\\/]engine[\\/]|[\\/]networking[\\/]LoraxClient\.tsx?$/;

function resolveRel(fromFile: string, spec: string): string | null {
  if (!spec.startsWith('.')) return null;
  const base = path.resolve(path.dirname(fromFile), spec);
  const candidates = [base, `${base}.tsx`, `${base}.ts`, path.join(base, 'index.tsx'), path.join(base, 'index.ts')];
  for (const c of candidates) {
    if (fs.existsSync(c) && fs.statSync(c).isFile()) return c;
  }
  return null;
}

function staticImports(file: string): string[] {
  const kind = file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const sf = ts.createSourceFile(file, fs.readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true, kind);
  const specs: string[] = [];
  for (const st of sf.statements) {
    if (ts.isImportDeclaration(st) && st.moduleSpecifier && ts.isStringLiteral(st.moduleSpecifier)) {
      if (st.importClause?.isTypeOnly) continue;
      specs.push(st.moduleSpecifier.text);
    } else if (
      ts.isExportDeclaration(st) &&
      st.moduleSpecifier &&
      ts.isStringLiteral(st.moduleSpecifier) &&
      !st.isTypeOnly
    ) {
      specs.push(st.moduleSpecifier.text);
    }
  }
  return specs;
}

function reach(entry: string): Set<string> {
  const seen = new Set<string>();
  const stack = [entry];
  while (stack.length > 0) {
    const file = stack.pop() as string;
    if (seen.has(file)) continue;
    seen.add(file);
    for (const spec of staticImports(file)) {
      const next = resolveRel(file, spec);
      if (next) stack.push(next);
    }
  }
  return seen;
}

function simulatedIn(files: Set<string>): string[] {
  return [...files]
    .filter(f => SIMULATED.test(f))
    .map(f => path.relative(SRC, f))
    .sort();
}

describe('T-1015 reach failure paths (t35)', () => {
  let dir: string;
  const engineRel = (fromDir: string) =>
    path.relative(fromDir, path.join(SRC, 'engine/Sabotage.ts')).split(path.sep).join('/').replace(/\.ts$/, '');

  beforeAll(() => {
    dir = fs.mkdtempSync(path.join(os.tmpdir(), 't1015-reach-chain-'));
  });

  afterAll(() => {
    fs.rmSync(dir, { recursive: true, force: true });
  });

  it('flags a transitive chain: Home-like -> intermediate -> simulated module', () => {
    const mid = path.join(dir, 'MidFixture.tsx');
    const home = path.join(dir, 'HomeChainFixture.tsx');
    fs.writeFileSync(mid, `import { SabotageEngine } from '${engineRel(dir)}';\nexport const m = SabotageEngine;\n`);
    fs.writeFileSync(home, `import { m } from './MidFixture';\nexport const h = m;\n`);
    const hit = simulatedIn(reach(home));
    expect(hit.length).toBeGreaterThan(0);
  });

  it('flags a static re-export of a simulated module', () => {
    const fixture = path.join(dir, 'HomeReexportFixture.tsx');
    fs.writeFileSync(fixture, `export { SabotageEngine } from '${engineRel(dir)}';\n`);
    expect(simulatedIn(reach(fixture)).length).toBeGreaterThan(0);
  });

  it('does not flag a type-only re-export of a simulated module', () => {
    const fixture = path.join(dir, 'HomeTypeReexportFixture.tsx');
    fs.writeFileSync(fixture, `export type { SabotageType } from '${engineRel(dir)}';\n`);
    expect(simulatedIn(reach(fixture))).toEqual([]);
  });

  it('ignores bare package specifiers without throwing', () => {
    const fixture = path.join(dir, 'HomeBareFixture.tsx');
    fs.writeFileSync(fixture, `import React from 'react';\nexport const r = React;\n`);
    expect(() => reach(fixture)).not.toThrow();
    expect(simulatedIn(reach(fixture))).toEqual([]);
  });
});
