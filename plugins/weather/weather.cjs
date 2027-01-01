'use strict'
const codes = {
  0:'晴', 1:'大部晴朗', 2:'局部多云', 3:'阴', 45:'雾', 48:'冻雾',
  51:'小毛毛雨', 53:'毛毛雨', 55:'强毛毛雨', 56:'轻冻毛毛雨', 57:'强冻毛毛雨',
  61:'小雨', 63:'中雨', 65:'大雨', 66:'轻冻雨', 67:'强冻雨',
  71:'小雪', 73:'中雪', 75:'大雪', 77:'雪粒', 80:'小阵雨', 81:'阵雨',
  82:'强阵雨', 85:'小阵雪', 86:'强阵雪', 95:'雷暴', 96:'雷暴伴小冰雹', 99:'雷暴伴大冰雹'
}
const condition = code => codes[code] ?? '未知天气'
async function weather({command,args,config}, get) {
  const poll = command === 'poll'
  const city = poll ? args : args.trim().replace(/^(?:请)?(?:帮我)?(?:查一下|查查|查询|看看)?/,'')
    .replace(/(?:今天|明天|未来七天|未来7天|现在|的|天气|预报|温度|气温|会下雨吗|怎么样|如何|[？?！!。\s])+$/,'')
    .replace(/^(今天|明天|现在)/,'').trim() || config.default_city
  if (!city) return '想查哪个城市的天气？'
  const geo = await get('https://geocoding-api.open-meteo.com/v1/search?' +
    new URLSearchParams({name:city,count:1,language:'zh'}))
  const place = geo.results?.[0]
  if (!place && !poll) return '未找到城市，请换个更完整的城市名。'
  if (![place?.latitude,place?.longitude].every(Number.isFinite)) throw Error('城市不可用')
  const data = await get('https://api.open-meteo.com/v1/forecast?' + new URLSearchParams({
    latitude:place.latitude,longitude:place.longitude,timezone:'auto',forecast_days:7,
    current:'temperature_2m,weather_code',daily:'weather_code,temperature_2m_min,temperature_2m_max'
  }))
  const {current:c,daily:d} = data
  if (!Number.isFinite(c.temperature_2m) || !Number.isInteger(c.weather_code) || d.time.length !== 7)
    throw Error('天气数据不完整')
  const days = d.time.map((date,i) => {
    const lo=d.temperature_2m_min[i], hi=d.temperature_2m_max[i], code=d.weather_code[i]
    if (![lo,hi,code].every(Number.isFinite)) throw Error('预报缺失')
    return date.slice(5)+' '+condition(code)+' '+lo+'~'+hi+'℃'
  })
  const name = place.name
  const forecast = name+' 当前'+condition(c.weather_code)+' '+c.temperature_2m+'℃，未来7天：'+days.join('；')
  if (!poll) return forecast
  const severe = [48,56,57,65,66,67,75,82,86,95,96,99]
  const warning = severe.includes(c.weather_code) ? name+' 当前有'+condition(c.weather_code)+'，出行注意安全' : ''
  return JSON.stringify({day:c.time.slice(0,10),hour:Number(c.time.slice(11,13)),forecast,warning})
}
module.exports = weather
if (require.main === module) {
  const signal = AbortSignal.timeout(8000)
  weather(JSON.parse(require('node:fs').readFileSync(0,'utf8')), async url => {
    const res = await fetch(url,{signal,redirect:'error'})
    if (!res.ok) throw Error('天气服务不可用')
    return res.json()
  }).then(text => console.log(JSON.stringify({text}))).catch(()=>{process.exitCode=1})
}
