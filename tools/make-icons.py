#!/usr/bin/env python3
"""从 logo/logo.png 生成 Windows 图标资源。

  python tools/make-icons.py

产物：
  assets/icon.ico          多尺寸 ICO（16/20/24/32/40/48/64/128/256）—— exe 资源、窗口、任务栏
  assets/tray.ico          托盘用 ICO（16/20/24/32）
  cmd/polo/cli/assets/tray.ico  同上（go:embed 进来给 systray 用）

改完 logo 之后必须重跑本脚本，再重新 build（.syso 是构建产物）。
"""
import os
import shutil
import sys

try:
    from PIL import Image
except ImportError:
    print("需要 Pillow：pip install pillow", file=sys.stderr)
    sys.exit(1)

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SRC = os.path.join(ROOT, "logo", "logo.png")
ASSETS = os.path.join(ROOT, "assets")

ICON_SIZES = [16, 20, 24, 32, 40, 48, 64, 128, 256]
TRAY_SIZES = [16, 20, 24, 32]

def main() -> int:
    if not os.path.exists(SRC):
        print(f"找不到 {SRC}", file=sys.stderr)
        return 1
    os.makedirs(ASSETS, exist_ok=True)
    im = Image.open(SRC).convert("RGBA")
    if im.size[0] != im.size[1]:
        print(f"提示：logo 不是正方形（{im.size}），会按最小边居中裁切", file=sys.stderr)
        side = min(im.size)
        im = im.crop(((im.size[0] - side) // 2, (im.size[1] - side) // 2,
                      (im.size[0] + side) // 2, (im.size[1] + side) // 2))

    icon = os.path.join(ASSETS, "icon.ico")
    im.save(icon, format="ICO", sizes=[(s, s) for s in ICON_SIZES])
    print(f"写入 {icon}（{len(ICON_SIZES)} 个尺寸，{os.path.getsize(icon)} 字节）")

    tray = os.path.join(ASSETS, "tray.ico")
    im.resize((32, 32), Image.LANCZOS).save(tray, format="ICO", sizes=[(s, s) for s in TRAY_SIZES])
    print(f"写入 {tray}（{os.path.getsize(tray)} 字节）")

    # go:embed 用的那份
    embed_dir = os.path.join(ROOT, "cmd", "polo", "cli", "assets")
    os.makedirs(embed_dir, exist_ok=True)
    shutil.copyfile(tray, os.path.join(embed_dir, "tray.ico"))
    print(f"复制到 {os.path.join(embed_dir, 'tray.ico')}")

    print("\n接下来（或直接跑 scripts/build.ps1）：")
    print('  go run ./tools/iconres -ico assets/icon.ico -out cmd/polo-gui/rsrc_windows.syso -product "Polo Agent"')
    print('  go run ./tools/iconres -ico assets/icon.ico -out cmd/polo/rsrc_windows.syso -product "Polo Agent CLI"')
    return 0

if __name__ == "__main__":
    raise SystemExit(main())
