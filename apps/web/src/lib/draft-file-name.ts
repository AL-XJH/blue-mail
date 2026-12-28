import { utf8ByteLength } from "./compose-address"

// 一次或多次重命名都要记住最初选取的文件。只有真正补加的同名文件能抵消缺件。
const originals = new WeakMap<File, File>()

export function originalDraftFile(file: File) {
  return originals.get(file) ?? file
}

export function addedDraftFileNames(files: File[], initial: Pick<ReadonlySet<File>, "has">) {
  return files
    .map(originalDraftFile)
    .filter((file) => !initial.has(file))
    .map((file) => file.name)
}

export function filenameStemEnd(name: string) {
  const dot = name.lastIndexOf(".")
  return dot > 0 && dot < name.length - 1 ? dot : name.length
}

export function draftFilenameError(file: File, value: string) {
  const name = value.trim()
  if (!name || name === "." || name === "..") return "请输入有效的文件名。"
  if (/[/\\\p{Cc}\p{Bidi_Control}\p{Cs}\u2028\u2029]/u.test(value))
    return "文件名不能包含路径分隔符、控制字符或换行。"
  if (utf8ByteLength(name) > 200) return "文件名超过 200 字节，请缩短后重试。"
  const suffix = file.name.slice(filenameStemEnd(file.name))
  if (name.slice(filenameStemEnd(name)) !== suffix) return "请保留原文件的扩展名。"
  return ""
}

export function renameDraftFile(files: File[], index: number, file: File, value: string) {
  if (!Number.isInteger(index) || files[index] !== file || draftFilenameError(file, value)) return
  const name = value.trim()
  if (name === file.name) return files
  const next = files.slice()
  const original = originalDraftFile(file)
  if (name === original.name) {
    next[index] = original
  } else {
    const renamed = new File([original], name, {
      type: original.type,
      lastModified: original.lastModified,
    })
    originals.set(renamed, original)
    next[index] = renamed
  }
  return next
}
