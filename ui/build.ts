import { build } from "esbuild";
import { compile, optimize } from "@tailwindcss/node";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL(".", import.meta.url));
const srcDir = path.join(root, "src");
const outDir = path.join(root, "../internal/server/static/app");

async function walkFiles(dir: string): Promise<string[]> {
  const entries = await readdir(dir, { withFileTypes: true });
  const files: string[] = [];
  for (const entry of entries) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...(await walkFiles(full)));
    } else if (/\.(tsx?|css)$/.test(entry.name)) {
      files.push(full);
    }
  }
  return files;
}

function extractCandidates(source: string): string[] {
  const set = new Set<string>();
  // Tokenize string literals & JSX class strings broadly; Tailwind v4 ignores non-utility tokens.
  const tokens = source.match(/[A-Za-z0-9_:/\[\]\(\)\.\-\!\@\#\%\*\&\>\+\=\,\?]+/g);
  if (tokens) {
    for (const tok of tokens) {
      if (tok.length <= 120) set.add(tok);
    }
  }
  return [...set];
}

await mkdir(outDir, { recursive: true });

// 1. Bundle React 19 + TypeScript SPA with esbuild
await build({
  entryPoints: [path.join(srcDir, "main.tsx")],
  outfile: path.join(outDir, "app.js"),
  bundle: true,
  format: "esm",
  platform: "browser",
  target: ["es2020"],
  jsx: "automatic",
  minify: true,
  sourcemap: false,
  define: {
    "process.env.NODE_ENV": '"production"',
  },
});

// 2. Compile Tailwind CSS v4 + custom design tokens
const cssSource = await readFile(path.join(srcDir, "styles.css"), "utf8");
const sourceFiles = await walkFiles(srcDir);
const candidateSet = new Set<string>();
for (const file of sourceFiles) {
  const content = await readFile(file, "utf8");
  for (const cand of extractCandidates(content)) {
    candidateSet.add(cand);
  }
}

const compiler = await compile(cssSource, {
  base: root,
  onDependency() {},
});
const builtCSS = compiler.build([...candidateSet]);
const optimizedCSS = optimize(builtCSS, { minify: true }).code;
await writeFile(path.join(outDir, "app.css"), optimizedCSS, "utf8");

console.log(
  `Built SPA: app.js + app.css (${(optimizedCSS.length / 1024).toFixed(1)} KB CSS, ${candidateSet.size} scanned tokens)`
);
