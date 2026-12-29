#!/bin/sh
# 两种 Web 镜像都在原生构建平台预压缩一次，保留原文件供不支持 gzip 的客户端使用。
set -eu
root=${1:?usage: precompress.sh DIST_DIRECTORY}
test -s "$root/index.html"
# -n 不记录源文件名和时间戳，避免相同内容在不同构建中产生不同的 gzip 字节。
# 增量构建时文件可能缩小到阈值以内。移除旧副本，否则 gzip_static 仍会发送旧内容。
# shellcheck disable=SC2016 # 文件名由 find 启动的子 shell 展开。
find "$root" -type f \( \
  -name '*.js' -o -name '*.css' -o -name '*.html' -o -name '*.svg' -o \
  -name '*.json' -o -name '*.txt' \
\) \( -size +512c -exec sh -ec '
  staged=
  cleanup() { if [ -n "$staged" ]; then rm -f -- "$staged"; fi; }
  trap cleanup EXIT
  trap "exit 1" HUP INT TERM
  for file do
    # gzip -f can remove an existing copy before successfully creating its
    # replacement. Keep the old entry until the whole stream is ready.
    staged=$(mktemp -- "${file%/*}/.blue-mail-gzip.XXXXXX")
    gzip -9 -n -c -- "$file" > "$staged"
    chmod --reference="$file" -- "$staged"
    touch --reference="$file" -- "$staged"
    mv -fT -- "$staged" "$file.gz"
    staged=
  done
' sh {} + -o -exec sh -ec '
  for file do
    if [ -f "$file.gz" ]; then rm -f -- "$file.gz"; fi
  done
' sh {} + \)
# 原文件从增量构建中移除后，上面的扫描不会再遇到它。只清理本脚本
# 管理的后缀，保留独立下载的压缩包。
find "$root" -type f \( \
  -name '*.js.gz' -o -name '*.css.gz' -o -name '*.html.gz' -o -name '*.svg.gz' -o \
  -name '*.json.gz' -o -name '*.txt.gz' \
\) -exec sh -ec '
  for copy do
    if [ ! -f "${copy%.gz}" ]; then rm -f -- "$copy"; fi
  done
' sh {} +
