#!/usr/bin/env python3
"""design/logo 生成链的单元测试（concepts.py + build_assets.py）。

为什么单独测：预览图集合是从 index.html 的引用反推出来的，中间有几处
容易悄悄出错——

  1. 文件名结尾的 -<数字> 到底是像素尺寸，还是 slug 的一部分？
     认错了不会报编译错，只会在对比页上看着不对。
  2. "已经没人引用的旧预览图"清理得对不对？漏了，仓库里就堆出死文件。
  3. "已经下线的概念留下的 SVG"清理得对不对？漏了，旧设计会被当成新设计
     渲染出来 —— 真相被生成物顶替。

这些错了编译器、go test、打包流程一个都发现不了。

关于沙箱：design/logo/svg/ 下的 SVG 是生成物、.gitignore 挡着不入库，
所以干净 checkout 里一个 SVG 都没有。这些测试要拿源 SVG 才能跑，于是
自己在临时目录里复刻一份（拷 HTML + 跑 concepts.py 生成 SVG），
不依赖仓库当前状态，也不往源码树里写东西。

用法: python3 design/logo/design_assets_test.py
"""

import os
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True  # 别在 design/logo 下留 __pycache__
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import build_assets  # noqa: E402


def make_sandbox():
    """在临时目录里复刻一份 design/logo：HTML + concepts.py 生成的 SVG。

    返回沙箱目录。调用方负责清理。
    """
    tmp = tempfile.mkdtemp(prefix="design-logo-")
    shutil.copy(os.path.join(HERE, "concepts.py"), tmp)
    for name in sorted(os.listdir(HERE)):
        if name.endswith(".html"):
            shutil.copy(os.path.join(HERE, name), tmp)
    subprocess.run(
        [sys.executable, "concepts.py"],
        cwd=tmp,
        check=True,
        stdout=subprocess.DEVNULL,
    )
    return tmp


class SandboxTestCase(unittest.TestCase):
    """把 build_assets 的工作目录指到沙箱，测试结束还原。"""

    def setUp(self):
        self.sandbox = make_sandbox()
        self.addCleanup(shutil.rmtree, self.sandbox, True)
        old = build_assets.HERE
        build_assets.HERE = self.sandbox
        self.addCleanup(setattr, build_assets, "HERE", old)


class PreviewTargetsTest(SandboxTestCase):
    def test_对比页引用的预览图都能对上源_svg(self):
        targets = build_assets.preview_targets()
        self.assertTrue(targets)
        seen = set()
        for png_rel, svg_rel, size in targets:
            self.assertTrue(png_rel.startswith("svg/"), png_rel)
            self.assertTrue(png_rel.endswith(".png"), png_rel)
            self.assertTrue(
                os.path.exists(os.path.join(build_assets.HERE, svg_rel)), svg_rel
            )
            self.assertGreater(size, 0)
            self.assertNotIn(png_rel, seen)
            seen.add(png_rel)

    def test_尺寸从文件名后缀取(self):
        kind, slug, size, svg_rel = build_assets._resolve_preview("app-e6-loop-spiral-32")
        self.assertEqual((kind, slug, size), ("app", "e6-loop-spiral", 32))
        self.assertEqual(svg_rel, "svg/app-e6-loop-spiral.svg")

    def test_没有后缀时用默认尺寸(self):
        _, _, size, _ = build_assets._resolve_preview("app-e6-loop-spiral")
        self.assertEqual(size, 512)
        _, _, size, _ = build_assets._resolve_preview("tray-e6-loop-spiral")
        self.assertEqual(size, 22)

    def test_slug_本身以数字结尾时不被当成尺寸(self):
        """app-foo-2.png 可能是"尺寸 2"，也可能是"slug 叫 foo-2"。

        两种读法都试，谁对得上源 SVG 用谁；都对不上就报错，不许瞎猜。
        """
        with tempfile.TemporaryDirectory() as tmp:
            os.makedirs(os.path.join(tmp, "svg"))
            open(os.path.join(tmp, "svg", "app-foo-2.svg"), "w").close()
            old = build_assets.HERE
            build_assets.HERE = tmp
            try:
                kind, slug, size, svg_rel = build_assets._resolve_preview("app-foo-2")
            finally:
                build_assets.HERE = old
        self.assertEqual(slug, "foo-2")
        self.assertEqual(size, 512)
        self.assertEqual(svg_rel, "svg/app-foo-2.svg")

    def test_两种读法都对不上时直接报错(self):
        with self.assertRaises(SystemExit):
            build_assets._resolve_preview("app-nope-2")


class CleanupPreviewsTest(unittest.TestCase):
    def test_没人引用的预览图被删掉_svg_不动(self):
        with tempfile.TemporaryDirectory() as tmp:
            svg_dir = os.path.join(tmp, "svg")
            os.makedirs(svg_dir)
            keep = os.path.join(svg_dir, "app-x.png")
            dead = os.path.join(svg_dir, "app-y.png")
            svg = os.path.join(svg_dir, "app-x.svg")
            for path in (keep, dead, svg):
                open(path, "wb").close()

            old_dir, old_here = build_assets.SVG_DIR, build_assets.HERE
            build_assets.SVG_DIR, build_assets.HERE = svg_dir, tmp
            try:
                build_assets.cleanup_previews(
                    [("svg/app-x.png", "svg/app-x.svg", 512)]
                )
            finally:
                build_assets.SVG_DIR, build_assets.HERE = old_dir, old_here

            self.assertTrue(os.path.exists(keep), "被引用的预览图不该被删")
            self.assertFalse(os.path.exists(dead), "没人引用的预览图该被删")
            self.assertTrue(os.path.exists(svg), "SVG 是渲染输入，不该被删")


class ConceptsCleanupTest(unittest.TestCase):
    def test_下线的概念留下的_svg_被删掉_png_不动(self):
        """旧 SVG 留着的话，页面还引用旧名字时会拿旧设计渲染出来。"""
        with tempfile.TemporaryDirectory() as tmp:
            shutil.copy(os.path.join(HERE, "concepts.py"), tmp)
            svg_dir = os.path.join(tmp, "svg")
            os.makedirs(svg_dir)
            stale = os.path.join(svg_dir, "app-gone-concept.svg")
            keep_png = os.path.join(svg_dir, "app-x.png")
            for path in (stale, keep_png):
                open(path, "wb").close()

            subprocess.run(
                [sys.executable, "concepts.py"],
                cwd=tmp,
                check=True,
                stdout=subprocess.DEVNULL,
            )

            self.assertFalse(os.path.exists(stale), "下线的概念留下的 SVG 该被删")
            self.assertTrue(os.path.exists(keep_png), "PNG 不归 concepts.py 管")
            self.assertTrue(
                os.path.exists(os.path.join(svg_dir, "app-e6-loop-spiral.svg")),
                "在用的概念照常生成",
            )


if __name__ == "__main__":
    unittest.main(verbosity=2)
