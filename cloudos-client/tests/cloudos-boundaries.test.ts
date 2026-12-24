import { readFileSync } from "node:fs";
import { relative, resolve, sep } from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";

function files(directory: string) {
  return ts.sys.readDirectory(resolve(directory), [".ts", ".tsx"], undefined, ["**/*"]);
}

function dependencies(file: string, text = readFileSync(file, "utf8")) {
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const imports: string[] = [];
  function visit(node: ts.Node) {
    if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
      if (node.moduleSpecifier && ts.isStringLiteralLike(node.moduleSpecifier)) imports.push(node.moduleSpecifier.text);
    } else if (ts.isCallExpression(node) && (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
      (ts.isIdentifier(node.expression) && node.expression.text === "require"))) {
      const target = node.arguments[0];
      imports.push(target && ts.isStringLiteralLike(target) ? target.text : "<computed>");
    } else if (ts.isImportTypeNode(node) && ts.isLiteralTypeNode(node.argument) && ts.isStringLiteral(node.argument.literal)) {
      imports.push(node.argument.literal.text);
    } else if (ts.isExternalModuleReference(node) && ts.isStringLiteral(node.expression)) {
      imports.push(node.expression.text);
    }
    ts.forEachChild(node, visit);
  }
  visit(source);
  return imports;
}

function projectPath(file: string) {
  return relative(process.cwd(), file).split(sep).join("/");
}

function localPath(file: string, specifier: string) {
  if (specifier.startsWith("@/")) return projectPath(resolve("src", specifier.slice(2)));
  if (specifier.startsWith(".")) return projectPath(resolve(file, "..", specifier));
  return specifier;
}

describe("CloudOS module boundaries", () => {
  it("checks type imports, re-exports and dynamic loads without matching comments", () => {
    expect(dependencies("sample.ts", `
      import type { Api } from "./types";
      export * from "vue";
      type Status = import("electron").Status;
      import("../../src/adapters/runtime"); require("node:fs"); import(path);
      // import "./ignored";
    `)).toEqual(["./types", "vue", "electron", "../../src/adapters/runtime", "node:fs", "<computed>"]);
  });

  it("compiles contracts and shared confirmation text using only ES builtins and contracts", () => {
    const contracts = files("src/contracts");
    expect(contracts.length).toBeGreaterThan(0);
    const pureModules = [...contracts, resolve("src/adapters/confirmation-text.ts")];
    for (const file of pureModules) {
      expect(dependencies(file).filter(specifier => !localPath(file, specifier).startsWith("src/contracts/")), file).toEqual([]);
      expect(readFileSync(file, "utf8"), file).not.toMatch(/\bdeclare\s+global\b|\binterface\s+Window\b/);
    }
    const program = ts.createProgram(pureModules, {
      target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext, moduleResolution: ts.ModuleResolutionKind.Bundler,
      strict: true, noEmit: true, lib: ["lib.es2022.d.ts"], types: [], skipLibCheck: true
    });
    expect(ts.getPreEmitDiagnostics(program).map(diagnostic => ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"))).toEqual([]);
  });

  it("keeps Electron independent of renderer code", () => {
    const violations: string[] = [];
    for (const file of files("electron")) {
      const origin = projectPath(file);
      for (const specifier of dependencies(file)) {
        const target = localPath(file, specifier);
        if (target === "electron" || target.startsWith("node:") || target.startsWith("electron/") || target.startsWith("src/contracts/")) continue;
        if (origin.startsWith("electron/main/") && target === "src/adapters/confirmation-text") continue;
        violations.push(`${origin} → ${specifier}`);
      }
    }
    expect(violations).toEqual([]);
  });

  it("does not load preview code or ship mock discovery through adapters", () => {
    const adapters = files("src/adapters");
    expect(adapters.length).toBeGreaterThan(0);
    for (const file of adapters) {
      expect(dependencies(file).filter(specifier => !/^src\/(adapters|contracts)\//.test(localPath(file, specifier))), file).toEqual([]);
      expect(readFileSync(file, "utf8")).not.toMatch(/fixture-windows|\/dev\/fixture/);
    }
  });
});
