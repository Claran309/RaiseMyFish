const test=require('node:test')
const assert=require('node:assert/strict')
const snapshot=require('./bili_sub.cjs')
test('直播间解析与动态长 ID 保真',async()=>{
  const q={args:'room:1',config:{include_dynamic:true}}
  const id='9999999999999999999'
  const v=JSON.parse(await snapshot(q,async url=>url.includes('get_info')?
    {uid:2,live_status:1,room_id:1,live_time:'now'}:{items:[{id_str:id}]}))
  assert.ok(v.live)
  assert.equal(v.dynamics[0].id,id)
  await assert.rejects(snapshot(q,async()=>({})))
})
