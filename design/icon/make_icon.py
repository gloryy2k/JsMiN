# Turns Glory's icon (design/icon/jsmin-source.png: a rounded square on a black field) into the exe icon.
# The black outside the rounded square becomes transparent. Writes cmd/jsmin/jsmin.ico (all Windows
# sizes), design/icon/jsmin-256.png and design/icon/sizes.png.
# Run from the repo root: python design/icon/make_icon.py — then rebuild the .syso (see cmd/jsmin/jsmin.rc).
from PIL import Image, ImageDraw

SRC = "design/icon/jsmin-source.png"
BOX, RADIUS = (88, 100, 1166, 1154), 170  # the rounded square in the source, measured on its pixels

src = Image.open(SRC).convert("RGBA")
x0, y0, x1, y1 = BOX
w, h = x1 - x0, y1 - y0
# anti-aliased mask: draw at 4x, shrink
k = 4
mask = Image.new("L", (w * k, h * k), 0)
ImageDraw.Draw(mask).rounded_rectangle((0, 0, w * k - 1, h * k - 1), radius=RADIUS * k, fill=255)
mask = mask.resize((w, h), Image.LANCZOS)
tile = src.crop(BOX)
tile.putalpha(mask)

side = max(w, h)
square = Image.new("RGBA", (side, side), (0, 0, 0, 0))
square.paste(tile, ((side - w) // 2, (side - h) // 2), tile)

sizes = [16, 20, 24, 32, 40, 48, 64, 128, 256]
imgs = [square.resize((n, n), Image.LANCZOS) for n in sizes]
imgs[-1].save("cmd/jsmin/jsmin.ico", format="ICO", sizes=[(n, n) for n in sizes], append_images=imgs[:-1])
imgs[-1].save("design/icon/jsmin-256.png")
sheet = Image.new("RGBA", (sum(sizes) + 10 * len(sizes), 256), (238, 241, 244, 255))
x = 0
for im in imgs:
    sheet.paste(im, (x, 256 - im.height), im)
    x += im.width + 10
sheet.save("design/icon/sizes.png")
print("ok")
