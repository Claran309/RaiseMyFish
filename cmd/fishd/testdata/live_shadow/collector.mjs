import { existsSync, readFileSync, writeFileSync } from 'node:fs'

const args = process.argv.slice(2)
const room = args[args.indexOf('--room') + 1]
const self = args[args.indexOf('--self-id') + 1]
const fixture = JSON.parse(readFileSync(new URL('./scenes.json', import.meta.url), 'utf8'))
if (room !== fixture.room || self !== fixture.self_uid) process.exit(2)

// 和 fishd 共用控制台时忽略 Ctrl+C，留给 fishd 的关停路径回收这个进程。
process.on('SIGINT', () => {})
writeFileSync(new URL('./collector.pid', import.meta.url), String(process.pid), { flag: 'wx' })
const emit = frame => console.log(JSON.stringify({ protocol: 1, room_id: room, ...frame }))
emit({ type: 'ready', self_id: self })

const remaining = new Set(Object.keys(fixture.stages))
setInterval(() => {
  for (const stage of remaining) {
    if (!existsSync(new URL('./' + stage, import.meta.url))) continue
    for (const message of fixture.stages[stage]) {
      emit({ type: 'event', ...message, at: new Date().toISOString() })
    }
    remaining.delete(stage)
  }
  emit({ type: 'heartbeat' })
}, 40)
