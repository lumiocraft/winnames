import csv,sys,collections
rows=list(csv.DictReader(open(sys.argv[1])))
procs=collections.OrderedDict()
for r in rows: procs.setdefault(r['proc'],[]).append(r)
print("| t (s) | "+" | ".join(p+" RSS MB" for p in procs)+" | coord/run heap alloc MB | heap inuse MB | goroutines | fds (run) |")
print("|"+"---|"*(len(procs)+5))
first=list(procs.values())[0]
for i,r in enumerate(first):
    cells=[]
    for p,v in procs.items(): cells.append(v[i]['rss_mb'] if i<len(v) else '')
    print(f"| {r['t_s']} | "+" | ".join(cells)+f" | {r['heap_alloc_mb']} | {r['heap_inuse_mb']} | {r['goroutines']} | {r['fds']} |")
print()
for p,v in procs.items():
    late=[float(x['rss_mb']) for x in v if int(x['t_s'])>=300]
    if len(late)>=3:
        print(f"{p}: RSS after 300s: min {min(late):.1f} max {max(late):.1f} first {late[0]:.1f} last {late[-1]:.1f} growth {late[-1]-late[0]:+.1f} MB over {len(late)} samples")
