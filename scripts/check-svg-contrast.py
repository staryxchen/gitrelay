#!/usr/bin/env python3
"""Verify WCAG 2.2 contrast ratios for gitrelay architecture SVG diagrams.

Checks:
- SC 1.4.11 Non-text Contrast (Level AA): >= 3.0:1 for all structural borders
  against both their inner fill and enclosing outer fill.
- SC 1.4.3 Contrast (Minimum) (Level AA): >= 4.5:1 for all text labels against
  their enclosing background fill.

Uses only the Python 3 standard library (zero third-party dependencies).
"""

from __future__ import annotations

import pathlib
import re
import sys
import xml.etree.ElementTree as ET
from dataclasses import dataclass

MIN_BORDER_CONTRAST = 3.0
MIN_TEXT_CONTRAST = 4.5

DEFAULT_SVG_PATHS = (
    "docs/assets/architecture-light.svg",
    "docs/assets/architecture-dark.svg",
)

HEX_COLOR_RE = re.compile(r"^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$")
CSS_COMMENT_RE = re.compile(r"/\*.*?\*/", re.DOTALL)
CSS_RULE_RE = re.compile(r"([^{}]+)\{([^{}]+)\}")


@dataclass(frozen=True)
class RectElement:
    x: float
    y: float
    width: float
    height: float
    fill: str | None
    stroke: str | None
    classes: tuple[str, ...]

    @property
    def area(self) -> float:
        return self.width * self.height

    def contains_point(self, px: float, py: float) -> bool:
        return self.x <= px <= self.x + self.width and self.y <= py <= self.y + self.height

    def strictly_contains_rect(self, other: RectElement) -> bool:
        return (
            self is not other
            and self.area > other.area
            and self.x <= other.x
            and self.y <= other.y
            and self.x + self.width >= other.x + other.width
            and self.y + self.height >= other.y + other.height
        )


def normalize_hex(value: str | None) -> str | None:
    if value is None:
        return None
    v = value.strip().lower()
    if not v or v == "none" or not HEX_COLOR_RE.match(v):
        return None
    if len(v) == 4:
        return f"#{v[1]*2}{v[2]*2}{v[3]*2}"
    return v


def relative_luminance(hex_color: str) -> float:
    r = int(hex_color[1:3], 16) / 255.0
    g = int(hex_color[3:5], 16) / 255.0
    b = int(hex_color[5:7], 16) / 255.0

    def linearize(channel: float) -> float:
        if channel <= 0.04045:
            return channel / 12.92
        return ((channel + 0.055) / 1.055) ** 2.4

    return 0.2126 * linearize(r) + 0.7152 * linearize(g) + 0.0722 * linearize(b)


def contrast_ratio(color1: str, color2: str) -> float:
    l1 = relative_luminance(color1)
    l2 = relative_luminance(color2)
    lighter = max(l1, l2)
    darker = min(l1, l2)
    return (lighter + 0.05) / (darker + 0.05)


def parse_declarations(body: str) -> dict[str, str]:
    props: dict[str, str] = {}
    for item in body.split(";"):
        if ":" not in item:
            continue
        key, val = item.split(":", 1)
        key = key.strip().lower()
        val = val.strip()
        if key and val:
            props[key] = val
    return props


def parse_css_classes(root: ET.Element) -> dict[str, dict[str, str]]:
    class_styles: dict[str, dict[str, str]] = {}
    for elem in root.iter():
        if elem.tag.endswith("style") and elem.text:
            cleaned = CSS_COMMENT_RE.sub("", elem.text)
            for selectors_raw, body in CSS_RULE_RE.findall(cleaned):
                decls = parse_declarations(body)
                for sel in selectors_raw.split(","):
                    sel = sel.strip()
                    if sel.startswith(".") and " " not in sel:
                        cls_name = sel[1:]
                        class_styles.setdefault(cls_name, {}).update(decls)
    return class_styles


def resolve_property(
    elem: ET.Element,
    prop: str,
    class_styles: dict[str, dict[str, str]],
) -> str | None:
    # SVG precedence: inline style > stylesheet class rule > presentation attribute
    inline_style = elem.attrib.get("style")
    if inline_style:
        inline_props = parse_declarations(inline_style)
        if prop in inline_props:
            return inline_props[prop]

    class_val: str | None = None
    for cls in elem.attrib.get("class", "").split():
        if cls in class_styles and prop in class_styles[cls]:
            class_val = class_styles[cls][prop]
    if class_val is not None:
        return class_val

    return elem.attrib.get(prop)


def find_enclosing_rect(rects: list[RectElement], target: RectElement) -> RectElement | None:
    containers = [r for r in rects if r.fill is not None and r.strictly_contains_rect(target)]
    if not containers:
        return None
    return min(containers, key=lambda r: r.area)


def find_text_background(rects: list[RectElement], x: float, y: float) -> RectElement | None:
    containers = [r for r in rects if r.fill is not None and r.contains_point(x, y)]
    if not containers:
        return None
    return min(containers, key=lambda r: r.area)


def check_svg(path: pathlib.Path) -> tuple[int, int, int, int, list[str]]:
    """Return (borders_passed, borders_total, texts_passed, texts_total, failures)."""
    tree = ET.parse(path)
    root = tree.getroot()
    class_styles = parse_css_classes(root)

    rects: list[RectElement] = []
    for elem in root.iter():
        if not elem.tag.endswith("rect"):
            continue
        x = float(elem.attrib.get("x", "0"))
        y = float(elem.attrib.get("y", "0"))
        width = float(elem.attrib.get("width", "0"))
        height = float(elem.attrib.get("height", "0"))
        fill = normalize_hex(resolve_property(elem, "fill", class_styles))
        stroke = normalize_hex(resolve_property(elem, "stroke", class_styles))
        classes = tuple(elem.attrib.get("class", "").split())
        rects.append(RectElement(x=x, y=y, width=width, height=height, fill=fill, stroke=stroke, classes=classes))

    if not rects:
        return 0, 0, 0, 0, [f"{path}: no <rect> elements found"]

    outer_canvas = max(rects, key=lambda r: r.area)

    borders_passed = 0
    borders_total = 0
    failures: list[str] = []

    for rect in rects:
        if rect is outer_canvas:
            continue
        if rect.stroke is None:
            continue
        # Exclude small decorative badge pills (height < 40px)
        if rect.height < 40 or rect.width < 100:
            continue

        borders_total += 1
        outer_rect = find_enclosing_rect(rects, rect)
        adjacent_fills: list[tuple[str, str]] = []
        if rect.fill is not None:
            adjacent_fills.append(("inner", rect.fill))
        if outer_rect is not None and outer_rect.fill is not None:
            adjacent_fills.append(("outer", outer_rect.fill))

        if not adjacent_fills:
            failures.append(
                f"{path}: structural border at ({rect.x:g},{rect.y:g} {rect.width:g}x{rect.height:g}) "
                f"has no adjacent fills to verify"
            )
            continue

        border_ok = True
        ratios_desc: list[str] = []
        for side, bg in adjacent_fills:
            ratio = contrast_ratio(rect.stroke, bg)
            ratios_desc.append(f"{side}={bg} ({ratio:.2f}:1)")
            if ratio < MIN_BORDER_CONTRAST:
                border_ok = False

        if border_ok:
            borders_passed += 1
        else:
            failures.append(
                f"{path}: FAIL border ({rect.x:g},{rect.y:g} {rect.width:g}x{rect.height:g}) "
                f"stroke={rect.stroke} vs {', '.join(ratios_desc)} (min {MIN_BORDER_CONTRAST:.1f}:1)"
            )

    texts_passed = 0
    texts_total = 0

    for elem in root.iter():
        if not elem.tag.endswith("text"):
            continue
        label = "".join(elem.itertext()).strip()
        if not label:
            continue
        x = float(elem.attrib.get("x", "0"))
        y = float(elem.attrib.get("y", "0"))
        fill = normalize_hex(resolve_property(elem, "fill", class_styles)) or "#000000"
        bg_rect = find_text_background(rects, x, y)
        texts_total += 1
        if bg_rect is None or bg_rect.fill is None:
            failures.append(f"{path}: FAIL text '{label}' at ({x:g},{y:g}) has no enclosing background rect")
            continue
        ratio = contrast_ratio(fill, bg_rect.fill)
        if ratio >= MIN_TEXT_CONTRAST:
            texts_passed += 1
        else:
            failures.append(
                f"{path}: FAIL text '{label}' fill={fill} on bg={bg_rect.fill} "
                f"({ratio:.2f}:1 < {MIN_TEXT_CONTRAST:.1f}:1)"
            )

    return borders_passed, borders_total, texts_passed, texts_total, failures


def main(argv: list[str]) -> int:
    repo_root = pathlib.Path(__file__).resolve().parent.parent
    raw_paths = argv[1:] if len(argv) > 1 else list(DEFAULT_SVG_PATHS)
    svg_paths = [pathlib.Path(p) if pathlib.Path(p).is_absolute() else repo_root / p for p in raw_paths]

    total_borders_passed = 0
    total_borders = 0
    total_texts_passed = 0
    total_texts = 0
    all_failures: list[str] = []

    for svg_path in svg_paths:
        if not svg_path.is_file():
            all_failures.append(f"Missing SVG file: {svg_path}")
            continue
        bp, bt, tp, tt, failures = check_svg(svg_path)
        total_borders_passed += bp
        total_borders += bt
        total_texts_passed += tp
        total_texts += tt
        all_failures.extend(failures)
        rel = svg_path.relative_to(repo_root) if svg_path.is_relative_to(repo_root) else svg_path
        print(
            f"{rel}: borders {bp}/{bt} (>= {MIN_BORDER_CONTRAST:.1f}:1), "
            f"text {tp}/{tt} (>= {MIN_TEXT_CONTRAST:.1f}:1)"
        )

    print(
        f"Total: borders {total_borders_passed}/{total_borders} passed, "
        f"text {total_texts_passed}/{total_texts} passed"
    )

    if total_borders == 0 or total_texts == 0:
        all_failures.append("No structural borders or text labels were verified.")

    if all_failures:
        for msg in all_failures:
            print(msg, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
