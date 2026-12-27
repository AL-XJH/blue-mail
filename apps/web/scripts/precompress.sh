#!/bin/sh
# 两种 Web 镜像都在原生构建平台预压缩一次，保留原文件供不支持 gzip 的客户端使用。
set -eu
root=${1:?usage: precompress.sh DIST_DIRECTORY}
test -s "$root/index.html"
# -n 不记录源文件名和时间戳，避免相同内容在不同构建中产生不同的 gzip 字节。
# 增量构建时文件可能缩小到阈值以内。移除旧副本，否则 gzip_static 仍会发送旧内容。
find "$root" -type f \( \
  -name '*.js' -o -name '*.css' -o -name '*.html' -o -name '*.svg' -o \
  -name '*.json' -o -name '*.txt' \
\) \( -size +512c -exec gzip -9 -n -k -f -- {} + -o -exec sh -ec '
  for file do
    if [ -f "$file.gz" ]; then rm -f -- "$file.gz"; fi
  done
' sh {} + \)
