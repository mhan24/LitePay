// Expand only <ui-*> tags. Go retains ownership of data, escaping and branches.
import { createElement, type ElementType } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { compile, optimize } from "@tailwindcss/node";
import { readFile, readdir, writeFile, mkdir } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import path from "node:path";
import { Alert, AlertDescription, AlertTitle } from "./components/alert";
import { Badge } from "./components/badge";
import { Button } from "./components/button";
import { Card, CardAction, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "./components/card";
import { Input } from "./components/input";
import { Item, ItemActions, ItemContent, ItemDescription, ItemGroup, ItemMedia, ItemTitle } from "./components/item";
import { NativeSelect, NativeSelectOption } from "./components/native-select";
import { Label } from "./components/label";
import { Separator } from "./components/separator";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./components/table";

const components = { Alert, AlertDescription, AlertTitle, Badge, Button, Card, CardAction,
  CardContent, CardDescription, CardFooter, CardHeader, CardTitle, Input, Item, ItemActions,
  ItemContent, ItemDescription, ItemGroup, ItemMedia, ItemTitle, Label, NativeSelect, NativeSelectOption, Separator,
  Table, TableBody, TableCell, TableHead, TableHeader, TableRow };
const byTag = new Map(Object.entries(components).map(([name, component]) =>
  [name.replace(/([a-z])([A-Z])/g, "$1-$2").toLowerCase(), component as ElementType]));
const root = fileURLToPath(new URL(".", import.meta.url));
const server = path.join(root, "../internal/server");
const rules = new Map<string, string>();
const hole = "__LITEPAY_UI_CHILDREN__";

// React renders the official component once per template occurrence. Hoist its
// static utility list into shared CSS instead of repeating it on every order row.
function componentMarkup(name: string, raw: string, selfClosing: boolean) {
  const component = byTag.get(name);
  if (!component) throw new Error("Unknown component: " + name);
  const attrs = new Map<string, string>();
  // Go actions are masked before this pass, including quoted Go expressions.
  for (const [token, key] of raw.matchAll(/([^\s=]+)(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s]+))?/g)) {
    if (attrs.has(key)) throw new Error("Duplicate attribute " + key + " on " + name);
    attrs.set(key, token);
  }
  function take(key: string) {
    const attr = attrs.get(key);
    attrs.delete(key);
    if (!attr) return undefined;
    const quoted = attr.match(/^[^=]+=\s*(["'])([\s\S]*)\1$/);
    if (!quoted) throw new Error("Quote component attribute " + attr);
    return quoted[2];
  }
  const as = take("as");
  if (as && !/^(a|article|aside|button|div|dl|form|h[1-6]|header|li|p|section|span|ul)$/.test(as))
    throw new Error("Invalid component element " + as);
  const variant = take("variant");
  const size = take("size");
  const cssClass = take("class");
  const props = { variant, size, "data-lp-root": "" };
  const empty = name === "input" || name === "separator";
  if (name === "input" && !selfClosing) throw new Error("Use a self-closing ui-input");
  const rendered = renderToStaticMarkup(createElement(component, props, empty ? undefined : hole));
  let originalTag = "";
  let shell = rendered.replace(/<([a-z][\w-]*)((?:\s+[^>]*?)?)(\/?)>/g, (tag, element, data, slash) => {
    const isRoot = data.includes('data-lp-root=""');
    const slot = data.match(/data-slot="([^"]+)"/)?.[1];
    if (!slot) return tag;
    let suffix = "";
    if (isRoot) {
      originalTag = element;
      data = data.replace(' data-lp-root=""', "");
      // Preserve native form attributes, Go conditions, ARIA and event hooks.
      for (const key of attrs.keys()) {
        if (/^[a-z][\w:-]*$/i.test(key)) {
          data = data.replace(new RegExp(' ' + key + '="[^"]*"', 'g'), "");
        }
      }
      suffix = Array.from(attrs.values(), value => " " + value).join("");
    }
    const id = ["sc", slot, isRoot && variant, isRoot && size].filter(Boolean).join("-");
    data = data.replace(/class="([^"]*)"/, (_, encoded) => {
      const utilities = encoded.replaceAll("&amp;", "&").replaceAll("&gt;", ">").replaceAll("&lt;", "<").replaceAll("&#x27;", "'").replaceAll("&quot;", '"').split(/\s+/);
      const groups = utilities.filter(c => /^(group|peer)(\/|$)|^lucide(?:-|$)/.test(c));
      const applied = utilities.filter(c => !groups.includes(c)).join(" ");
      if (rules.has(id) && rules.get(id) !== applied) throw new Error("Class collision: " + id);
      rules.set(id, applied);
      const classes = [id, ...groups, isRoot && cssClass].filter(Boolean).join(" ");
      return 'class="' + classes + '"';
    });
    return "<" + ((isRoot && as) || element) + data + suffix + slash + ">";
  });
  if (!originalTag) throw new Error("Missing root for " + name);
  if (as && originalTag !== as) shell = shell.replace("</" + originalTag + ">", "</" + as + ">");
  if (empty) return { open: shell, close: "" };
  const [open, close] = shell.split(hole);
  if (close === undefined) throw new Error("Missing child slot for " + name);
  return { open, close };
}

function expand(source: string) {
  const actions: string[] = [];
  const masked = source.replace(/{{[\s\S]*?}}/g, action => "LPGOACTION" + (actions.push(action) - 1) + "END");
  const stack: { name: string; close: string }[] = [];
  const html = masked.replace(/<(\/?)ui-([\w-]+)\b((?:[^>"']|"[^"]*"|'[^']*')*)>/g,
    (_, end, name, attrs: string) => {
      if (end) {
        const last = stack.pop();
        if (last?.name !== name) throw new Error("Unmatched closing component " + name);
        return last.close;
      }
      const selfClosing = attrs.trimEnd().endsWith("/");
      const { open, close } = componentMarkup(name, attrs.replace(/\/\s*$/, ""), selfClosing);
      if (selfClosing) return open + close;
      stack.push({ name, close });
      return open;
    });
  if (stack.length) throw new Error("Unclosed component " + stack.at(-1)!.name);
  return html.replace(/LPGOACTION(\d+)END/g, (_, n) => actions[Number(n)]);
}

const outputs = new Map<string, string>();
const generated = "{{/* Generated by ui/build.ts from ui/templates/";
for (const name of (await readdir(path.join(root, "templates"))).sort()) {
  if (!name.endsWith(".html")) continue;
  try {
    const source = await readFile(path.join(root, "templates", name), "utf8");
    outputs.set(path.join(server, "templates", name),
      generated + name + ". */}}\n" + expand(source));
  } catch (e) { throw new Error(name, { cause: e }); }
}
const css = await readFile(path.join(root, "styles.css"), "utf8");
const applied = [...rules].map(([cls, list]) => "." + cls + " { @apply " + list + "; }").join("\n");
const compiler = await compile(css + "\n@layer components {\n" + applied + "\n}", { base: root, onDependency() {} });
outputs.set(path.join(server, "static/ui/components.css"), optimize(compiler.build([]), { minify: true }).code);
const notices = await Promise.all(["components/LICENSE.md", "node_modules/lucide-react/LICENSE",
  "node_modules/tailwindcss/LICENSE"].map(name => readFile(path.join(root, name), "utf8")));
outputs.set(path.join(server, "static/ui/NOTICE.txt"), notices.join("\n\n"));

for (const name of await readdir(path.join(server, "templates"))) {
  const file = path.join(server, "templates", name);
  if (name.endsWith(".html") && !outputs.has(file) && (await readFile(file, "utf8")).startsWith(generated))
    throw new Error("Generated template has no source: " + name);
}
for (const [file, content] of outputs) {
  if (process.argv.includes("--check")) {
    if (await readFile(file, "utf8") !== content) throw new Error("Rebuild " + path.relative(root, file));
  } else {
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, content);
  }
}
