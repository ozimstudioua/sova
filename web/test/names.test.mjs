// A name that is defined nowhere breaks a button only when it is pressed:
// the build does not notice it. This looks for such names in every file.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { compile, compileModule } from 'svelte/compiler';
import { parseAst } from 'vite';

const src = new URL('../src/', import.meta.url);
const browser = new Set(
  (Object.getOwnPropertyNames(globalThis).join(' ') +
    ' undefined window document location history navigator localStorage sessionStorage alert confirm open close print' +
    ' requestAnimationFrame cancelAnimationFrame getComputedStyle matchMedia addEventListener removeEventListener scrollTo scrollY' +
    ' innerWidth innerHeight devicePixelRatio visualViewport screen caches indexedDB createImageBitmap CSS Node NodeFilter Element' +
    ' HTMLElement HTMLInputElement Image File FileReader DOMParser XMLHttpRequest DataTransfer ResizeObserver IntersectionObserver' +
    ' MutationObserver KeyboardEvent MouseEvent PointerEvent').split(' '));

function bind(p, to) {
  if (!p) return;
  if (p.type === 'Identifier') to.add(p.name);
  else if (p.type === 'ObjectPattern') p.properties.forEach((x) => bind(x.value || x.argument, to));
  else if (p.type === 'ArrayPattern') p.elements.forEach((x) => bind(x, to));
  else if (p.type === 'AssignmentPattern') bind(p.left, to);
  else if (p.type === 'RestElement') bind(p.argument, to);
}
function declare(x, to) {
  if (!x) return;
  if (x.type === 'VariableDeclaration') x.declarations.forEach((d) => bind(d.id, to));
  else if (x.type === 'FunctionDeclaration' || x.type === 'ClassDeclaration') bind(x.id, to);
  else if (x.type === 'ImportDeclaration') x.specifiers.forEach((s) => to.add(s.local.name));
  else if (/^Export/.test(x.type)) declare(x.declaration, to);
}
const scoped = /^(Program|BlockStatement|StaticBlock|SwitchStatement|CatchClause|For(In|Of)?Statement)$|Function|^Class/;

export function undefinedNames(code) {
  const miss = new Set();
  const walk = (n, up) => {
    if (!n || typeof n.type !== 'string') return;
    if (/Specifier$/.test(n.type) || n.type === 'MetaProperty') return;
    if (n.type === 'Identifier') {
      if (!up.some((s) => s.has(n.name)) && !browser.has(n.name)) miss.add(n.name);
      return;
    }
    let names = up;
    if (scoped.test(n.type)) {
      const own = new Set();
      if (/Function/.test(n.type)) {
        own.add('arguments');
        n.params.forEach((p) => bind(p, own));
      }
      if (n.type === 'CatchClause') bind(n.param, own);
      bind(n.id, own);
      if (Array.isArray(n.body)) n.body.forEach((x) => declare(x, own));
      n.cases?.forEach((c) => c.consequent.forEach((x) => declare(x, own)));
      declare(n.init, own);
      declare(n.left, own);
      names = [own, ...up];
    }
    for (const [k, v] of Object.entries(n)) {
      if (k === 'property' && n.type === 'MemberExpression' && !n.computed) continue;
      if (k === 'key' && !n.computed) continue;
      if (k === 'label') continue;
      if (Array.isArray(v)) v.forEach((x) => walk(x, names));
      else if (v && typeof v === 'object') walk(v, names);
    }
  };
  walk(parseAst(code), []);
  return [...miss];
}

test('the check sees a name that is not defined', () => {
  assert.deepEqual(undefinedNames('import { a } from "x"; function f({ b }) { let c = { a, b, d }; for (const e of c) e.d(); }'), ['d']);
});

test('no file uses a name that is not defined', () => {
  const bad = [];
  for (const f of readdirSync(src, { recursive: true })) {
    if (!/\.(svelte|js)$/.test(f)) continue;
    const text = readFileSync(new URL(f, src), 'utf8');
    const opts = { generate: 'client', filename: f };
    const code = f.endsWith('.svelte') ? compile(text, opts).js.code : f.endsWith('.svelte.js') ? compileModule(text, opts).js.code : text;
    for (const n of undefinedNames(code)) bad.push(`${f}: ${n}`);
  }
  assert.deepEqual(bad, []);
});
