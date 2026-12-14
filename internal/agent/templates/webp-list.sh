# The WebP copies of a site's images, the newest first. Runs as the site's owner.
# $1 the site's files, $2 the copies, $3 how many. Each record ends with a zero
# byte: when it was made, its size, the image's size, the image's path.
set -u
cd -- "$2" 2>/dev/null || exit 0
find . -type f -name '*.webp' -printf '%C@ %s %P\0' 2>/dev/null | sort -zrn | head -zn "$3" | while IFS=' ' read -r -d '' at now f; do
  f=${f%.webp}
  was=$(stat -c %s -- "$1/$f" 2>/dev/null) || continue
  printf '%s %s %s %s\0' "${at%.*}" "$now" "$was" "$f"
done
