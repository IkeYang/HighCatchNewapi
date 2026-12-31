import assert from 'node:assert/strict'
import test from 'node:test'
import { enrol,selected } from './enrol.mjs'

const spec={after:105,approved:[{id:101,revision:'first',fixed:true}]}
const choice=(id,revision='first')=>({id,revision})
const service={
  get(id){
    if(id===108)return
    return {id,rev:'first',dynamic:id===106,models:['model-a'],name:'not exported',
      base:'https://mock.example.org',key:'disposable-demo'}
  }
}
test('future additions and individually approved revisions only',()=>{
  const scope=enrol([choice(101),choice(106)],spec,service)
  assert.deepEqual(scope.map(c=>c.id),[101,106])
  assert.deepEqual(Object.keys(scope[0]).sort(),['base','id','key','models','revision'])
  for(const denied of [[choice(102)],[choice(101,'second')],[choice(106),choice(106)],[],[choice('106')],[{...choice(106),extra:true}],Array(33).fill(choice(106))]){
    let read=false
    assert.throws(()=>enrol(denied,spec,{get(){read=true}}))
    assert.equal(read,false)
  }
})
test('no replacement under the old revision or fixed item outside approval',()=>{
  assert.deepEqual(enrol([choice(106,'second'),choice(107),choice(108)],spec,service),[])
  assert.throws(()=>selected([choice(108)],{}))
})
