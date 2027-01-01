'use strict'
// 只访问公开接口，ID 按十进制字符串处理，避免动态长整型丢精度。
async function snapshot({args,config}, get) {
  const match = /^(uid|room):([1-9]\d{0,19})$/.exec(args)
  if (!match) throw Error('目标无效')
  const [,kind,id] = match
  const byRoom = kind === 'room'
  const liveAPI = 'https://api.live.bilibili.com/'
  let info = await get(liveAPI + (byRoom ? 'room/v1/Room/get_info?room_id=' : 'room/v1/Room/getRoomInfoOld?mid=') + id)
  if (!byRoom && info.liveStatus === 1 && !info.liveTime && Number.isSafeInteger(info.roomid))
    info = await get(liveAPI+'room/v1/Room/get_info?room_id='+info.roomid)
  const uid = byRoom ? String(info.uid) : id
  if (!/^[1-9]\d*$/.test(uid)) throw Error('无效 UID')
  const state = info.live_status ?? (info.roomStatus === 0 ? 0 : info.liveStatus)
  if (![0,1,2].includes(state)) throw Error('缺少直播状态')
  const live = state === 1
  const room = info.room_id ?? info.roomid
  const session = live ? String(info.live_time || info.liveTime || '') : ''
  if (live && (!session || !room)) throw Error('缺少场次')
  const liveFact = 'UID '+uid+' 已开播 '+(info.title || '')+' https://live.bilibili.com/'+room
  const dynamics = []
  if (config.include_dynamic) {
    const feed = await get('https://api.bilibili.com/x/polymer/web-dynamic/v1/feed/space?host_mid='+uid)
    if (!Array.isArray(feed.items) || feed.has_more && !feed.items.length) throw Error('动态不可用')
    for (const item of feed.items) {
      if (!/^[1-9]\d*$/.test(item.id_str)) throw Error('动态 ID 无效')
      const d = item.modules?.module_dynamic
      const excerpt = d?.desc?.text || d?.major?.archive?.title || d?.major?.article?.title || ''
      dynamics.push({id:item.id_str,fact:'UID '+uid+' 新动态 '+excerpt.slice(0,240)+' https://t.bilibili.com/'+item.id_str})
    }
  }
  return JSON.stringify({live,session,liveFact,dynamics})
}
module.exports = snapshot
if (require.main === module) {
  const signal = AbortSignal.timeout(8000)
  snapshot(JSON.parse(require('node:fs').readFileSync(0,'utf8')), async url => {
    const res = await fetch(url,{signal,redirect:'error',headers:{'User-Agent':'Mozilla/5.0',Referer:'https://www.bilibili.com/'}})
    if (!res.ok) throw Error('服务不可用')
    const body = await res.json()
    if (body.code !== 0 || !body.data) throw Error('查询失败')
    return body.data
  }).then(text=>console.log(JSON.stringify({text}))).catch(()=>{process.exitCode=1})
}
