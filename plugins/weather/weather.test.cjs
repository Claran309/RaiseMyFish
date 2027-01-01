const test=require('node:test')
const assert=require('node:assert/strict')
const weather=require('./weather.cjs')
test('无定位、晨报和 WMO',async()=>{
  assert.match(await weather({args:'明天会下雨吗',config:{}}),/城市/)
  const week=x=>Array(7).fill(x)
  const data=JSON.parse(await weather({command:'poll',args:'测试'},async url=>url.includes('geocoding')?
    {results:[{name:'测试',latitude:1,longitude:2}]}:
    {current:{time:'2030-01-01T08:30',weather_code:95,temperature_2m:12},
    daily:{time:week('2030-01-01'),weather_code:week(0),temperature_2m_min:week(2),temperature_2m_max:week(12)}}))
  assert.match(data.warning,/雷暴/)
  assert.equal(data.hour,8)
  assert.equal(data.forecast.match(/晴/g).length,7)
})
