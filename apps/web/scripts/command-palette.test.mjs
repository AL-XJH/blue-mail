import { test } from "node:test"
import assert from "node:assert/strict"
import { searchCommands } from "../src/lib/command-palette.ts"

const commands = [
  { label: "2026 Sent", aliases: ["folder"] },
  { label: "已发送", aliases: ["Sent", "文件夹"] },
  { label: "Sent", aliases: ["folder"] },
  { label: "sent [a+b]", aliases: ["folder"] },
]

test("palette ranks exact labels, aliases and prefixes while preserving sidebar order", () => {
  assert.deepEqual(searchCommands(commands, "  ＳＥＮＴ  "), [
    commands[2],
    commands[1],
    commands[3],
    commands[0],
  ])
  assert.deepEqual(searchCommands(commands, "folder"), [commands[0], commands[2], commands[3]])
  assert.equal(searchCommands(commands, "　 "), commands)
})

test("tokens match literally across fields of the same command", () => {
  assert.deepEqual(searchCommands(commands, "sent　文件夹"), [commands[1]])
  assert.deepEqual(searchCommands(commands, "[A+B] sent"), [commands[3]])
  assert.deepEqual(searchCommands(commands, "2026 文件夹"), [])
  assert.deepEqual(searchCommands(commands, ".*"), [])
})
