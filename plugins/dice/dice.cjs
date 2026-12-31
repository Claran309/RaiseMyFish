'use strict'
const { randomInt } = require('node:crypto')
const { args, config } = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
function draw(input) {
  const text = input.trim().replace(/[吧！!。]+$/, '')
  if (/抽(?:个)?签/.test(text)) {
    const choices = text.split(/抽(?:个)?签/).pop().replace(/^[：:]/, '').split(/[，,、\s]+/).filter(Boolean)
    const pool = choices.length > 1 ? choices : ['大吉', '中吉', '小吉', '平']
    return '抽签结果：' + pool[randomInt(pool.length)]
  }
  const natural = /^(?:请)?(?:帮我)?(?:掷|扔|摇|投)([一二两三四五六七八九十]|\d{1,2})?[颗个枚]?(?:(\d+)面)?骰子?$/.exec(text)
  const count = natural?.[1]?.replace('两', '二') ?? '1'
  const nChinese = '一二三四五六七八九十'.indexOf(count) + 1
  const expr = natural
    ? (nChinese || count) + 'd' + (natural[2] ?? config?.sides ?? 6)
    : text.replace(/^(?:请)?(?:帮我)?(?:掷(?:个)?骰子?|roll|随机一个数)\s*/i, '')
  const match = /^(\d{1,2})(?:d(\d{1,6}))?$/i.exec(expr || '1')
  const n = Number(match?.[1])
  const sides = Number(match?.[2] ?? config?.sides ?? 6)
  if (!Number.isInteger(n) || n < 1 || n > 20 || !Number.isInteger(sides) || sides < 2 || sides > 100000)
    return '用法 /dice [NdM]，1 到 20 颗，每颗 2 到 100000 面'
  const rolls = Array.from({ length: n }, () => randomInt(1, sides + 1))
  return n + 'd' + sides + '：' + rolls.join(' + ') + ' = ' + rolls.reduce((a, b) => a + b)
}
console.log(JSON.stringify({ text: draw(args) }))
