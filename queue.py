# Compare unbatched to shared commits with the very same workload. No pacing.
# From the repository root: python3 queue.py origin/architecture-shared-commit
import json, os, subprocess, sys, tempfile


def run(ref, together):
    with tempfile.TemporaryDirectory() as tmp:
        files = {}
        for file in ('store.go', 'schema.go'):
            src = 'core/internal/store/' + file
            text = subprocess.check_output(['git', 'show', ref + ':' + src], text=True)
            if file == 'store.go':
                acquire = 'b, err := d.acquire(ctx)' if 'b, err := d.acquire(ctx)' in text else 'err := d.acquire(ctx)'
                assert acquire in text
                text = text.replace(acquire, 'start := time.Now()\n\t' + acquire + '\n\tacquired := time.Now()')
                point = 'for _, wake := range tx.wakes {'
                assert point in text
                text = text.replace(point, '''end := time.Now()
    pc,_,_,_:=runtime.Caller(1)
    println("QUEUED",runtime.FuncForPC(pc).Name(),acquired.Sub(start).Nanoseconds(),end.Sub(start).Nanoseconds())
    ''' + point)
            files[os.path.abspath(src)] = tmp + '/' + file
            with open(tmp + '/' + file,'w') as f: f.write(text)
        with open(tmp+'/overlay.json','w') as f: json.dump({'Replace': files},f)
        cmd=['go','test','-count=3','-overlay='+tmp+'/overlay.json','-run','^TestHundredAgents$','-v','./core/internal/app']
        r=subprocess.run(cmd,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,env={**os.environ,'JOIN_LOAD':'1','TOGETHER':'1' if together else ''})
        if r.returncode: print(r.stdout);sys.exit(1)
        print(ref,'barrier' if together else 'burst')
        for part in r.stdout.split('=== RUN')[1:]:
            results=[]
            for i in part.splitlines():
                if i.startswith('QUEUED'):
                    _,who,q,elapsed=i.split()
                    results.append((who,int(q)/1e6,int(elapsed)/1e6))
            live=[x for x in results if '/loop.(' in x[0] or '/tools.(' in x[0]]
            assert len(live)==600, len(live)
            def pct(v,k):return round(sorted(x[k] for x in v)[(len(v)*99-1)//100],2)
            print('p99 ms (all queue, active queue, active total):',pct(results,1),pct(live,1),pct(live,2),flush=True)


for mode in (False,True):
    for ref in ('HEAD', sys.argv[1]): run(ref,mode)
