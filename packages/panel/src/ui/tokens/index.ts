import { toKebabCase } from "./css.ts";
import { type Palette, palette } from "./palette.ts";
import { acrylicTheme, candyTheme, darkTheme, lightTheme, type SemanticTheme } from "./themes.ts";

type Primitive = string | number | boolean;

type DotPaths<T> = {
  [K in keyof T & (string | number)]: T[K] extends Primitive ? `${K}` : `${K}.${DotPaths<T[K]>}`;
}[keyof T & (string | number)];

export type TokenPath = DotPaths<Palette> | DotPaths<SemanticTheme>;

export function tokenVarName(path: TokenPath): `--al-${string}` {
  const kebab = path
    .split(".")
    .map((segment) => toKebabCase(segment))
    .join("-");
  return `--al-${kebab}`;
}

export function cssVar(path: TokenPath): `var(--al-${string})` {
  return `var(${tokenVarName(path)})`;
}

export type { Palette, SemanticTheme };
export { acrylicTheme, candyTheme, darkTheme, lightTheme, palette };
