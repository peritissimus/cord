// Installed once in the dedicated ECMAScript worker. All device operations
// pass through one JSON-only interface to the MCP host.
(transport => {
  "use strict";
  const {parse, stringify} = JSON;
  const call = request => {
    const reply = parse(transport(stringify(request)));
    if (reply.error) throw new Error(reply.error);
    return reply.value;
  };
  const text = value => {
    if (typeof value !== "string" || /[\uD800-\uDFFF]/u.test(value))
      throw new TypeError("Expected well-formed Unicode text");
    return value;
  };
  function app(name, options = {}, open = true) {
    if (!options || typeof options !== "object" || Array.isArray(options) ||
        Object.keys(options).some(k => k !== "session" && k !== "background" && k !== "phone"))
      throw new TypeError("Expected options {session, background, phone}");
    const {session = "", background = false, phone = ""} = options;
    if ("session" in options && !text(session).trim()) throw new TypeError("Expected a session name");
    if ("phone" in options && !text(phone).trim()) throw new TypeError("Expected a phone from list_phones");
    if (typeof background !== "boolean") throw new TypeError("background must be boolean");
    const info = call({op:open?"app":"current",app:text(name),session:text(session),background,phone:text(phone)});
    const send = (op,args={}) => call({...args,op,handle:info.handle});
    const locator = (query, {exact=false,index,timeout=5}={}) =>
      ({query:text(query),exact,index,timeout});
    const element = ref => Object.freeze({
      ref:text(ref),
      tap:({expect,gone=false,timeout=5}={})=>{
        if (expect === undefined) return send("click",{ref});
        const want = {query:text(expect),exact:false,timeout};
        // A result that already holds would prove nothing.
        if (send("exists",want) !== gone)
          throw new Error(`"${expect}" is already ${gone ? "gone" : "on screen"}, expect something the tap changes`);
        send("click",{ref});
        try { return send("wait",{...want,gone}); }
        catch (e) { throw new Error(`uncertain: tapped once, but "${expect}" did not ${gone ? "go away" : "appear"}. Inspect, do not repeat the tap. ${e.message}`); }
      },
      longPress:()=>send("longPress",{ref}),
      read:()=>send("element",{ref}),
    });
    const editor = Object.freeze({
      read:()=>send("read"),
      fill:value=>send("fill",{text:text(value)}),
      clear:()=>send("fill",{text:""}),
      insert:value=>send("insert",{text:text(value)}),
      select:(start,end)=>send("select",{start,end}),
      selectText:(query,index)=>send("selectText",{query:text(query),index}),
      moveTo:start=>send("select",{start,end:start}),
      moveToEnd:()=>send("moveToEnd"),
      replace:(query,value,index)=>send("replace",{query:text(query),text:text(value),index}),
      undo:()=>send("undo"),
    });
    return Object.freeze({
      app:info.app,session:info.session,phone:info.phone,editor,
      snapshot:({fresh=false}={})=>send("snapshot",{fresh}),
      screenshot:({size}={})=>send("screenshot",{size}),
      ref:element,
      find:(q,options)=>element(send("find",locator(q,options)).ref),
      exists:(q,options)=>send("exists",locator(q,options)),
      waitFor:(q,options={})=>send("wait",{...locator(q,options),gone:options.gone??false}),
      swipe:direction=>send("swipe",{direction}),
      flick:(direction,{x,y}={})=>send("flick",{direction,x,y}),
      collect:({pages=10,direction="up",images=false,size=600}={})=>
        send("collect",{max:pages,direction,images,size}),
      scrollTo:(q,{direction="up",max=8,exact=false,index}={})=>
        element(send("scrollTo",{query:text(q),direction,max,exact,index}).ref),
      tap:(x,y)=>send("tapAt",{x,y}),
      longPress:(x,y)=>send("longPress",{x,y}),
      key:key=>send("key",{key:text(key)}),
      open:url=>send("open",{url:text(url)}),
      close:()=>send("close"),
    });
  }
  Object.defineProperty(globalThis,"cord",{value:Object.freeze({
    app:(name,opts)=>app(name,opts,true),
    current:(name,opts)=>app(name,opts,false),
  })});
  Object.defineProperty(globalThis,"console",{value:Object.freeze({
    log:(...args)=>call({op:"log",text:args.map(item=>typeof item==="string"?item:stringify(item)).join(" ")})
  })});
})
