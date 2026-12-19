# Writes the OCSF classes ToOCSF uses, and every object they reach, as the
# OCSF schema server compiles them, for ocsf_test.go: python3 vendor.py 1.1.0 1.1.0.json
# OCSF (https://schema.ocsf.io) is Apache-2.0. Profile attributes are left out: kigumi applies none.
import json,sys,urllib.request,os
ver=sys.argv[1]; out=sys.argv[2]
B=f"https://schema.ocsf.io/api/{ver}"
def get(path):
    with urllib.request.urlopen(B+path, timeout=60) as r: return json.load(r)
def trim(attrs):
    t={}
    items=attrs.items() if isinstance(attrs,dict) else [next(iter(i.items())) for i in attrs]
    for name,a in items:
        if a.get('profile') or a.get('profiles'): continue
        x={'type':a['type'],'requirement':a.get('requirement','optional')}
        if a.get('is_array'): x['is_array']=True
        if a.get('enum'): x['enum']=sorted(int(k) if k.lstrip('-').isdigit() else k for k in a['enum'])
        if a.get('object_type'): x['object_type']=a['object_type']
        t[name]=x
    return t
classes={}; objects={}; todo=[]
for c in ['authentication','account_change','entity_management','api_activity','web_resource_access_activity']:
    d=get(f"/classes/{c}")
    attrs=trim(d['attributes'])
    classes[c]={'uid':d['uid'],'category_uid':d['category_uid'],'attributes':attrs,'constraints':d.get('constraints') or {}}
    todo+= [a['object_type'] for a in attrs.values() if 'object_type' in a]
while todo:
    o=todo.pop()
    if o in objects: continue
    d=get(f"/objects/{o}")
    attrs=trim(d['attributes'])
    objects[o]={'attributes':attrs,'constraints':d.get('constraints') or {}}
    todo+=[a['object_type'] for a in attrs.values() if 'object_type' in a and a['object_type'] not in objects]
types=get("/data_types")
base={k:(v.get('type') or k) for k,v in types.items()}
json.dump({'version':ver,'source':B,'classes':classes,'objects':objects,'types':base},open(out,'w'),indent=1,sort_keys=True)
print(ver,len(classes),len(objects),os.path.getsize(out))
