# Makes WebP copies of a site's JPEG and PNG files. Runs as the site's owner.
# $1 the site's files, $2 the copies. A copy has the date of its image: another
# date means the image was replaced. IMAGE.webp.no marks one that WebP does not
# make smaller. Ends with one line: files saved-bytes waiting.
set -u
umask 0027
ulimit -v 2000000
src=$1 dst=$2 deadline=$((SECONDS + ${3:-1500}))
cd -- "$dst" || exit 1
date_of() { stat -c %Y -- "$1" 2>/dev/null; }

find . -type f -name '*.tmp' -mmin +60 -delete
find . -type f \( -name '*.webp' -o -name '*.webp.no' \) -print0 | while IFS= read -r -d '' f; do
  img=${f%.no}; img=${img%.webp}
  if [ ! -f "$src/$img" ] || [ "$(date_of "$src/$img")" != "$(date_of "$f")" ]; then rm -f -- "$f"; fi
done
find . -mindepth 1 -type d -empty -delete

waiting=0
while IFS= read -r -d '' f; do
  out=$f.webp
  [ -e "$out" ] || [ -e "$out.no" ] && continue
  if [ $SECONDS -ge $deadline ]; then waiting=$((waiting + 1)); continue; fi
  mkdir -p -- "$(dirname -- "$out")" || exit 1
  case ${f,,} in
    *.png) how=(-near_lossless 60) ;;
    *) how=(-q 82) ;;
  esac
  was=$(stat -c %s -- "$src/$f") || continue
  timeout 120 nice -n 19 cwebp -quiet -metadata icc "${how[@]}" "$src/$f" -o "$out.tmp" >/dev/null 2>&1
  code=$?
  if [ $code -eq 0 ] &&
    [ "$(stat -c %s -- "$out.tmp")" -lt $((was * 9 / 10)) ]; then
    touch -r "$src/$f" -- "$out.tmp" && mv -f -- "$out.tmp" "$out"
  else
    # A broken image is not tried again, a full disk is not the image's fault.
    if [ $code -ne 0 ] && ! head -c 100000 /dev/zero >"$out.tmp"; then
      rm -f -- "$out.tmp"
      exit 1
    fi
    rm -f -- "$out.tmp"
    touch -r "$src/$f" -- "$out.no" || exit 1
  fi
done < <(cd -- "$src" && find . -name '.*' ! -name . -prune -o -type f \( -iname '*.jpg' -o -iname '*.jpeg' -o -iname '*.png' \) -size +4k -size -40M -print0)

files=0 saved=0
while IFS= read -r -d '' f; do
  files=$((files + 1))
  saved=$((saved + $(stat -c %s -- "$src/${f%.webp}" 2>/dev/null || echo 0) - $(stat -c %s -- "$f")))
done < <(find . -type f -name '*.webp' -print0)
echo "$files $saved $waiting"
