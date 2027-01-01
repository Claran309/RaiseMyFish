'use strict'
const test=require('node:test')
const assert=require('node:assert/strict')
const {pinned,bounded,isPublic}=require('./public.cjs')
const {parse}=require('./link_parser.cjs')
test('仅公网，固定连接地址及累计上限',async()=>{
  for (const ip of ['::','::1','::ffff:127.0.0.1','::ffff:8.8.8.8','fc00::1','fe80::1','2002::1','2001:db8::1','100.64.0.1','169.254.1.1','127.1.1.1','10.0.0.1'])
    assert.equal(isPublic(ip),false,ip)
  assert.ok(isPublic('2606:4700:4700::1111'))
  const url=new URL('https://example.org/')
  await assert.rejects(pinned(url,async()=>[{address:'8.8.8.8'},{address:'::1'}]))
  await assert.rejects(pinned(new URL('http://2130706433')))
  await assert.rejects(pinned(new URL('file:///test')))
  const opts=await pinned(url,async()=>[{address:'8.8.8.8'}])
  opts.lookup('',{},(_,ip)=>assert.equal(ip,'8.8.8.8'))
  await assert.rejects(bounded([Buffer.alloc(524288),Buffer.alloc(1)],{left:524288}))
})
test('单跳、视频和长文一次摘要',async()=>{
  await assert.rejects(parse('https://b23.tv/x',async()=>new URL('https://b23.tv/y')))
  const v=await parse('https://b23.tv/x',async(url,short)=>{
    if(short)return new URL('https://www.bilibili.com/video/av123')
    assert.equal(url.search,'?aid=123')
    return JSON.stringify({code:0,data:{title:'视频标题',owner:{name:'作者'},stat:{like:1}}})
  })
  assert.match(v,/视频标题/)
  let count=0
  const text=await parse('https://example.org',async()=>'<title>T</title><script>secret</script>'+ '正文'.repeat(400),
    async prompt=>{count++;assert.ok(!prompt.includes('secret'));return '摘'.repeat(350)})
  assert.equal(count,1)
  assert.equal(text,'T｜'+'摘'.repeat(300))
  assert.match(await parse('https://github.com/a/b/pull/1',async()=>JSON.stringify({merged:true})),/merged/)
})
