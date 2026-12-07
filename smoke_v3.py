import ctypes, json, base64
from ctypes import POINTER, Structure, c_char_p, c_size_t, c_uint32, c_uint8, c_void_p
class B(Structure): _fields_=[("ptr",c_void_p),("len",c_size_t)]
class A(Structure): _fields_=[("abi_version",c_uint32),("call",c_void_p),("free_buffer",c_void_p),("shutdown",c_void_p)]
lib=ctypes.CDLL(r"dist\workbuddy-v3.dll")
init=lib.cliproxy_plugin_init; init.argtypes=[c_void_p,POINTER(A)]; init.restype=ctypes.c_int
api=A(); assert init(None,ctypes.byref(api))==0
call=lib.cliproxyPluginCall; call.argtypes=[c_char_p,POINTER(c_uint8),c_size_t,POINTER(B)]; call.restype=ctypes.c_int
free=lib.cliproxyPluginFree; free.argtypes=[c_void_p,c_size_t]
def inv(m,p=None):
    raw=json.dumps(p).encode() if p is not None else b""
    req=(c_uint8*len(raw)).from_buffer_copy(raw) if raw else None
    r=B(); rc=call(m.encode(),req,len(raw),ctypes.byref(r))
    d=ctypes.string_at(r.ptr,r.len) if r.ptr else b""
    if r.ptr: free(r.ptr,r.len)
    return rc,(json.loads(d) if d else None)
rc,o=inv("plugin.register",{"config_yaml":""}); print("register",o["ok"],o["result"]["metadata"]["Name"],"schema",o["result"]["schema_version"])
_,o=inv("auth.identifier"); print("identifiers",o["result"]["identifiers"])
ca=open(r"E:\codearts-6e6074ce37cf4204a01e02dbcbebbf35.json","rb").read()
_,o=inv("auth.parse",{"FileName":"codearts-x.json","RawJSON":base64.b64encode(ca).decode()})
r=o["result"]; print("auth.parse handled",r["Handled"],"provider",(r.get("Auth") or {}).get("Provider"))
print("V3 ABI SMOKE PASSED")

# management routes (no host bridge in smoke → listAuthFiles errors gracefully)
def mgmt(method, path, body=None):
    p={"Method":method,"Path":path,"Headers":{},"Query":{}}
    if body is not None: p["Body"]=base64.b64encode(json.dumps(body).encode()).decode()
    _,o=inv("management.handle",p)
    res=o.get("result",{})
    raw=base64.b64decode(res.get("Body","") or "") if res.get("Body") else b""
    try: parsed=json.loads(raw) if raw else None
    except Exception: parsed=None
    return res.get("StatusCode"), parsed

sc,body=mgmt("GET","/v0/management/plugins/models")
print("GET /plugins/models ->",sc)
# provider-prefixed paths must normalize (not 404)
for path in ["/v0/management/plugins/workbuddy-cn/scheduling",
             "/v0/management/plugins/workbuddy/growth/tasks?auth_index=x",
             "/v0/management/plugins/codearts/accounts/status"]:
    sc,_=mgmt("GET",path)
    print("GET",path,"->",sc,"(normalized)" if sc!=404 else "(404 FAIL)")
sc,_=mgmt("POST","/v0/management/plugins/workbuddy-cn/scheduling",{"enabled":True})
print("POST scheduling enabled ->",sc)
print("MGMT SMOKE DONE")

print("=== OAuth start ===")
for prov in ["codearts","workbuddy-cn","workbuddy"]:
    sc,body=mgmt("POST","/v0/management/plugins/%s/oauth/start"%prov,{"provider":prov})
    ok = bool(body and body.get("url"))
    print(prov,"oauth start ->",sc,"url" if ok else "NO URL")
print("OAUTH SMOKE DONE")
