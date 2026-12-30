# Diagnostic only. From the repo root: python3 burst.py [start]
# TOGETHER=1 makes the scripted agents all wait for one another before replying.
import json,os,sys,tempfile,subprocess
root=tempfile.TemporaryDirectory()
if len(sys.argv)<2:sys.argv.append('base')
p=os.path.abspath('core/internal/store/store.go')
s=open(p).read().replace('err := d.acquire(ctx)','start := time.Now()\n\terr := d.acquire(ctx)\n\tacquired := time.Now()').replace('for _, wake := range tx.wakes {','done := time.Now()\n\tpc,_,line,_:=runtime.Caller(1)\n\tprintln("QUEUED",runtime.FuncForPC(pc).Name(),line,acquired.Sub(start).Nanoseconds(),done.Sub(acquired).Nanoseconds(),tx.callback.Nanoseconds(),tx.commit.Nanoseconds())\n\tfor _, wake := range tx.wakes {').replace('type Tx struct {','type Tx struct {\n\tcallback,commit time.Duration').replace('if err := watched(tx, fn); err != nil {','started:=time.Now()\n\tif err := watched(tx, fn); err != nil {').replace('fault.Point("store/write/before-commit")','tx.callback=time.Since(started)\n\tfault.Point("store/write/before-commit")\n\tstarted=time.Now()').replace('fault.Point("store/write/after-commit")','tx.commit=time.Since(started)\n\tfault.Point("store/write/after-commit")')
open(root.name+'/join-queue.go','w').write(s)
replace={p:root.name+'/join-queue.go'}
q=os.path.abspath('core/internal/loop/runtime.go');s=open(q).read();start=s.index('for {\n\t\tfound, err')
if sys.argv[1]=='pace':
 s=s.replace('for _, a := range found.ready {','for _, a := range found.ready {\n\t\ts.mu.Lock();pending:=s.slots[a]==nil;s.mu.Unlock()\n\t\tif pending {select {case <-ctx.Done(): return nil; case <-tick.C:}}')
 s=s[:start]+'tick:=time.NewTicker(11*time.Millisecond);defer tick.Stop()\n\t'+s[start:]
if sys.argv[1]=='start':
 s=s.replace('if have == nil {','if have==nil && phase==Starting {n:=0;for _,cur:=range s.slots{if cur.phase==Starting{n++}};if n>=2{s.mu.Unlock();return}}\n\tif have == nil {',1)
 q2=os.path.abspath('core/internal/loop/drive.go');open(root.name+'/join-drive.go','w').write(open(q2).read().replace('s.setPhase(slot, Inference)','s.setPhase(slot, Inference);s.signal()'));replace[q2]=root.name+'/join-drive.go'
open(root.name+'/join-paced.go','w').write(s);replace[q]=root.name+'/join-paced.go'
json.dump({'Replace':replace},open(root.name+'/join-queue.json','w'))

command=['go','test','-count='+os.getenv('COUNT','2'),'-overlay='+root.name+'/join-queue.json','-run','^TestHundredAgents$','-v','./core/internal/app']
r=subprocess.run(command,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,env={**os.environ,'JOIN_LOAD':'1'})
if r.returncode: print(r.stdout);sys.exit(1)
print('In ms [mean, p99] for: queue | held | callback | commit')
import collections,sys,statistics
s=r.stdout.split('=== RUN')[1:]
for part in s:
 x=collections.defaultdict(list)
 for i in part.splitlines():
  if i.startswith('QUEUED'):
   _,f,l,*v=i.split();x[f.split('/')[-1]+':'+l].append(tuple(int(u)/1e6 for u in v))
  if i.startswith('---'):print(i)
 def pct(a):
  y=sorted(a);return [round(n,3) for n in (statistics.mean(y),y[(len(y)*99-1)//100])]
 for k in sorted(x):
  print(k,len(x[k]),*(pct(a) for a in zip(*x[k])))
 print('all',pct([u[0] for g in x.values() for u in g]))
