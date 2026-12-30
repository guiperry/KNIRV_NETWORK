/**
 * T-877 (AT0.1) section 6 honesty gate, reachability form (t39 test sub-piece).
 *
 * The rev3 HomeGroundHonesty test checks behaviour. This test checks the static
 * import graph: a Home path must not statically reach simulated modules (engine/*,
 * networking/LoraxClient) beyond what the store already reaches.
 *
 * Walk: TypeScript AST, top-level import / re-export declarations only. Type-only
 * imports and dynamic import() calls are not edges (lazy loads on Public are allowed).
 *
 * Known limit (accepted, AT2.1): useKnirvarena.tsx imports engine modules at top level,
 * so GameUI reaches them through the store. This test therefore asserts that GameUI
 * adds NO simulated module beyond the store's set, and that the walker is not vacuous.
 */
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import * as ts from 'typescript';

const SRC = path.resolve(__dirname, '../../../../src');
const GAME_UI = path.join(SRC, 'components/game/GameUI.tsx');
const STORE = path.join(SRC, 'components/game/stores/useKnirvarena.tsx');
const SIMULATED = /[\\/]engine[\\/]|[\\/]networking[\\/]LoraxClient\.tsx?$/;

function resolveRel(fromFile: string, spec: string): string | null {
  if (!spec.startsWith('.')) return null;
  const base = path.resolve(path.dirname(fromFile), spec);
  const candidates = [
    base,
    `${base}.tsx`,
    `${base}.ts`,
    path.join(base, 'index.tsx'),
    path.join(base, 'index.ts'),
  ];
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

describe('T877 section 6 honesty: Home path static reachability', () => {
  it('walker is not vacuous: the store reaches simulated modules (positive control)', () => {
    expect(simulatedIn(reach(STORE)).length).toBeGreaterThan(0);
  });

  it('GameUI adds no simulated module beyond the store set (Home path)', () => {
    const storeSet = new Set(simulatedIn(reach(STORE)));
    const extra = simulatedIn(reach(GAME_UI)).filter(f => !storeSet.has(f));
    expect(extra).toEqual([]);
  });

  it('GameUI has no direct static value import of a simulated module', () => {
    const direct = staticImports(GAME_UI).filter(spec => /(^|\/)(engine|networking)\/|LoraxClient/.test(spec));
    expect(direct).toEqual([]);
  });

  describe('failure path: a Home-like file that imports a simulated module is caught', () => {
    let dir: string;

    beforeAll(() => {
      dir = fs.mkdtempSync(path.join(os.tmpdir(), 't877-reach-'));
    });

    afterAll(() => {
      fs.rmSync(dir, { recursive: true, force: true });
    });

    it('flags a static engine import', () => {
      const rel = path.relative(dir, path.join(SRC, 'engine/Sabotage.ts')).split(path.sep).join('/');
      const fixture = path.join(dir, 'HomeFixture.tsx');
      fs.writeFileSync(fixture, `import { SabotageEngine } from '${rel.replace(/\.ts$/, '')}';\nexport const x = SabotageEngine;\n`);
      expect(simulatedIn(reach(fixture)).length).toBeGreaterThan(0);
    });

    it('does not flag a type-only or dynamic engine import', () => {
      const rel = path.relative(dir, path.join(SRC, 'engine/Sabotage.ts')).split(path.sep).join('/');
      const fixture = path.join(dir, 'HomeLazyFixture.tsx');
      fs.writeFileSync(
        fixture,
        `import type { SabotageType } from '${rel.replace(/\.ts$/, '')}';\n` +
          `export const load = () => import('${rel.replace(/\.ts$/, '')}');\nexport type T = SabotageType;\n`,
      );
      expect(simulatedIn(reach(fixture))).toEqual([]);
    });
  });
});
