'use strict'
const net = require('node:net')
const dns = require('node:dns').promises
const http = require('node:http')
const https = require('node:https')

// 仅允许全球单播，保守拒绝转换、隧道、文档、共享和特殊用途前缀。
const blocked = new net.BlockList()
for (const block of [
  '0.0.0.0/8','10.0.0.0/8','100.64.0.0/10','127.0.0.0/8','169.254.0.0/16',
  '172.16.0.0/12','192.0.0.0/24','192.0.2.0/24','192.31.196.0/24','192.52.193.0/24',
  '192.88.99.0/24','192.168.0.0/16','192.175.48.0/24','198.18.0.0/15','198.51.100.0/24',
  '203.0.113.0/24','224.0.0.0/3','2001::/23','2001:db8::/32','2002::/16','3fff::/20','2620:4f:8000::/48'
]) {
  const [ip,bits] = block.split('/')
  blocked.addSubnet(ip,Number(bits),net.isIPv6(ip)?'ipv6':'ipv4')
}
const global6 = new net.BlockList()
global6.addSubnet('2000::',3,'ipv6')
function isPublic(ip) {
  if (net.isIPv4(ip)) return !blocked.check(ip)
  return net.isIPv6(ip) && !ip.includes('%') && global6.check(ip,'ipv6') && !blocked.check(ip,'ipv6')
}
async function pinned(url, resolve=dns.lookup) {
  if (!['https:','http:'].includes(url.protocol) || url.username || url.password) throw Error('无效协议或身份')
  const host = url.hostname.replace(/^\[|\]$/g,'')
  const rows = net.isIP(host) ? [{address:host}] : await resolve(host,{all:true,verbatim:true})
  if (!rows.length || rows.some(row=>!isPublic(row.address))) throw Error('禁止非公网地址')
  const ip = rows[0].address
  // 保留原始 Host、TLS SNI 和证书检查，禁用连接池及自动二次解析。
  return {agent:false,autoSelectFamily:false,family:net.isIP(ip),lookup:(_host,_opts,done)=>done(null,ip,net.isIP(ip))}
}
async function bounded(res,budget) {
  const chunks = []
  for await (const part of res) {
    budget.left -= part.length
    if (budget.left<0) throw Error('响应过大')
    chunks.push(part)
  }
  return Buffer.concat(chunks).toString('utf8')
}
function publicClient() {
  const signal = AbortSignal.timeout(8000)
  const budget = {left:512*1024}
  return async (url,short=false)=>{
    const options = await pinned(url)
    signal.throwIfAborted()
    const transport = url.protocol==='https:'?https:http
    const res = await new Promise((resolve,reject)=>{
      transport.get(url,{...options,signal,headers:{'User-Agent':'RaiseMyFish/1.0','Accept-Encoding':'identity'}},resolve)
        .once('error',reject)
    })
    try {
      if (short && [301,302,303,307,308].includes(res.statusCode) && res.headers.location)
        return new URL(res.headers.location,url)
      if (short || res.statusCode!==200 || Number(res.headers['content-length'])>budget.left ||
          !/^(?:text\/(?:html|plain)|application\/(?:json|xhtml\+xml))(?:;|$)/i.test(res.headers['content-type']||''))
        throw Error('拒绝跳转或不支持的响应')
      return await bounded(res,budget)
    } finally { res.destroy() }
  }
}
module.exports = {pinned,publicClient,bounded,isPublic}
