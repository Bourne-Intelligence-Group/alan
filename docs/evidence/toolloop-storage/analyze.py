import json, math
def fit(xs, ys):
    lx=[math.log(x) for x in xs]; ly=[math.log(y) for y in ys]
    n=len(xs); mx=sum(lx)/n; my=sum(ly)/n
    return sum((a-mx)*(b-my) for a,b in zip(lx,ly))/sum((a-mx)**2 for a in lx)
grid=[json.loads(l) for l in open('runtime-grid.jsonl')]
def series(kind,m,key,restart=0):
    pts=sorted((r['Case']['Turns'], (r[key] if not callable(key) else key(r))) for r in grid if r['Admissible'] and r['Case']['Kind']==kind and r['Case']['Bytes']==m and r['Case']['RestartEvery']==restart)
    return pts
for m in (1024,128,10240):
  for key in ['FileBytes','HistoryBytes','RunSeconds','ReplaySeconds','OpenSeconds','RequestBytes','ReplayPeakHeapMiB',('allocs',lambda r:r['AllocsPerCommit']*r['Commits'])]:
    name=key if isinstance(key,str) else key[0]; k=key if isinstance(key,str) else key[1]
    pts=series('fixed',m,k)
    if len(pts)>=3:
      big=[p for p in pts if p[0]>=8]
      print(m,name,'all-fit %.2f'%fit(*zip(*pts)),'n>=8 fit %.2f'%fit(*zip(*big)) if len(big)>=2 else '', pts)
scale=[json.loads(l) for l in open('synthetic-scaling.jsonl')]
print()
for m in (1024,10240,102400):
  for rep in ['C1-full','C1z-full-flate','C2-segments','C3-content-addressed','C4-delta-K64']:
    pts=sorted((r['Turns'],r['StoredBytes']) for r in scale if r['M']==m and r['Repr']==rep and not r.get('Skipped') and not r['Variable'])
    if len(pts)>=2: print(m,rep,'stored-bytes exponent %.2f'%fit(*zip(*pts)), [(t,round(b/2**20,1)) for t,b in pts])
  pts=sorted((r['Turns'],r['RequestBytes']) for r in scale if r['M']==m and r['Repr']=='C2-segments' and not r['Variable'])
  if len(pts)>=2: print(m,'request bytes exponent %.2f'%fit(*zip(*pts)))
  pts=sorted((r['Turns'],r['PredictedC1Bytes']) for r in scale if r['M']==m and r['Repr']=='C1-full' and not r['Variable'])
  if len(pts)>=2: print(m,'C1 analytic exponent %.2f'%fit(*zip(*pts)))
