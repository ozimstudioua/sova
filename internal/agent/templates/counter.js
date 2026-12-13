// The visitor counter. Nginx returns this file as one line in single quotes:
// end every statement with a semicolon, use double quotes only, no dollar
// sign, no backslash, no comment after code.
(()=>{
if(window.sovaCounter||window.self!==window.top||navigator.doNotTrack==="1"||navigator.globalPrivacyControl)return;
window.sovaCounter=1;
let last;
let ref="";
try{ref=new URL(document.referrer).hostname;}catch(e){}
const send=()=>{
if(location.pathname===last)return;
last=location.pathname;
const q=new URLSearchParams(location.search);
const p=new URLSearchParams({p:last,r:ref});
for(const k of ["utm_source","utm_medium","utm_campaign"])if(q.get(k))p.set(k,q.get(k).slice(0,80));
ref="";
fetch("/.well-known/sova-view?"+p,{credentials:"omit",cache:"no-store",referrerPolicy:"no-referrer",keepalive:true}).catch(()=>{});
};
const push=history.pushState;
history.pushState=function(...a){push.apply(this,a);setTimeout(send,0);};
addEventListener("popstate",send);
if(document.prerendering)document.addEventListener("prerenderingchange",send,{once:true});else send();
})();
