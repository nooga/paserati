// @ts-nocheck
// x op= e uses the value x had before e ran, for every kind of target.
// expect: ok
const got=[];
const L=(...a)=>{got.push(a.join(' '))};
const C=(n,f)=>{let r;try{r=f()}catch(e){r=e.name}L(n,[].concat(r).join())};
C('local +=',()=>{let x=7;x+=++x;return x});C('seq +=',()=>{let x=7;const r=(x+=(x=3,2));return [x,r]});C('nest +=',()=>{let x=7;x+=x+=2;return x});
C('pattern +=',()=>{let x=7;x+=([x]=[2],3);return x});C('closure +=',()=>{let x=7;const f=()=>{x=2;return 3};x+=f();return x});C('later +=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x+=f();f=()=>{x=5;return 2}}return x});
C('captured +=',()=>{let x=7;(()=>{x+=++x})();return x});C('getter +=',()=>{let x=7;const q={get v(){x=2;return 3}};x+=q.v;return x});C('valueOf +=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x+=q*1;return x});
C('member +=',()=>{const q={p:7};q.p+=++q.p;return q.p});C('index +=',()=>{const q=[7];let i=0;q[i]+=(q[0]=3,i=1,2);return q});C('private +=',()=>{class P{#a=7;r(){this.#a+=++this.#a;return this.#a}}return new P().r()});
C('const +=',()=>{const l=[];const c=7;try{c+=l.push(1)}catch(e){l.push(e.name)}return l});
C('local -=',()=>{let x=7;x-=++x;return x});C('seq -=',()=>{let x=7;const r=(x-=(x=3,2));return [x,r]});C('nest -=',()=>{let x=7;x-=x-=2;return x});
C('pattern -=',()=>{let x=7;x-=([x]=[2],3);return x});C('closure -=',()=>{let x=7;const f=()=>{x=2;return 3};x-=f();return x});C('later -=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x-=f();f=()=>{x=5;return 2}}return x});
C('captured -=',()=>{let x=7;(()=>{x-=++x})();return x});C('getter -=',()=>{let x=7;const q={get v(){x=2;return 3}};x-=q.v;return x});C('valueOf -=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x-=q*1;return x});
C('member -=',()=>{const q={p:7};q.p-=++q.p;return q.p});C('index -=',()=>{const q=[7];let i=0;q[i]-=(q[0]=3,i=1,2);return q});C('private -=',()=>{class P{#a=7;r(){this.#a-=++this.#a;return this.#a}}return new P().r()});
C('const -=',()=>{const l=[];const c=7;try{c-=l.push(1)}catch(e){l.push(e.name)}return l});
C('local *=',()=>{let x=7;x*=++x;return x});C('seq *=',()=>{let x=7;const r=(x*=(x=3,2));return [x,r]});C('nest *=',()=>{let x=7;x*=x*=2;return x});
C('pattern *=',()=>{let x=7;x*=([x]=[2],3);return x});C('closure *=',()=>{let x=7;const f=()=>{x=2;return 3};x*=f();return x});C('later *=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x*=f();f=()=>{x=5;return 2}}return x});
C('captured *=',()=>{let x=7;(()=>{x*=++x})();return x});C('getter *=',()=>{let x=7;const q={get v(){x=2;return 3}};x*=q.v;return x});C('valueOf *=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x*=q*1;return x});
C('member *=',()=>{const q={p:7};q.p*=++q.p;return q.p});C('index *=',()=>{const q=[7];let i=0;q[i]*=(q[0]=3,i=1,2);return q});C('private *=',()=>{class P{#a=7;r(){this.#a*=++this.#a;return this.#a}}return new P().r()});
C('const *=',()=>{const l=[];const c=7;try{c*=l.push(1)}catch(e){l.push(e.name)}return l});
C('local /=',()=>{let x=7;x/=++x;return x});C('seq /=',()=>{let x=7;const r=(x/=(x=3,2));return [x,r]});C('nest /=',()=>{let x=7;x/=x/=2;return x});
C('pattern /=',()=>{let x=7;x/=([x]=[2],3);return x});C('closure /=',()=>{let x=7;const f=()=>{x=2;return 3};x/=f();return x});C('later /=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x/=f();f=()=>{x=5;return 2}}return x});
C('captured /=',()=>{let x=7;(()=>{x/=++x})();return x});C('getter /=',()=>{let x=7;const q={get v(){x=2;return 3}};x/=q.v;return x});C('valueOf /=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x/=q*1;return x});
C('member /=',()=>{const q={p:7};q.p/=++q.p;return q.p});C('index /=',()=>{const q=[7];let i=0;q[i]/=(q[0]=3,i=1,2);return q});C('private /=',()=>{class P{#a=7;r(){this.#a/=++this.#a;return this.#a}}return new P().r()});
C('const /=',()=>{const l=[];const c=7;try{c/=l.push(1)}catch(e){l.push(e.name)}return l});
C('local %=',()=>{let x=7;x%=++x;return x});C('seq %=',()=>{let x=7;const r=(x%=(x=3,2));return [x,r]});C('nest %=',()=>{let x=7;x%=x%=2;return x});
C('pattern %=',()=>{let x=7;x%=([x]=[2],3);return x});C('closure %=',()=>{let x=7;const f=()=>{x=2;return 3};x%=f();return x});C('later %=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x%=f();f=()=>{x=5;return 2}}return x});
C('captured %=',()=>{let x=7;(()=>{x%=++x})();return x});C('getter %=',()=>{let x=7;const q={get v(){x=2;return 3}};x%=q.v;return x});C('valueOf %=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x%=q*1;return x});
C('member %=',()=>{const q={p:7};q.p%=++q.p;return q.p});C('index %=',()=>{const q=[7];let i=0;q[i]%=(q[0]=3,i=1,2);return q});C('private %=',()=>{class P{#a=7;r(){this.#a%=++this.#a;return this.#a}}return new P().r()});
C('const %=',()=>{const l=[];const c=7;try{c%=l.push(1)}catch(e){l.push(e.name)}return l});
C('local **=',()=>{let x=7;x**=++x;return x});C('seq **=',()=>{let x=7;const r=(x**=(x=3,2));return [x,r]});C('nest **=',()=>{let x=7;x**=x**=2;return x});
C('pattern **=',()=>{let x=7;x**=([x]=[2],3);return x});C('closure **=',()=>{let x=7;const f=()=>{x=2;return 3};x**=f();return x});C('later **=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x**=f();f=()=>{x=5;return 2}}return x});
C('captured **=',()=>{let x=7;(()=>{x**=++x})();return x});C('getter **=',()=>{let x=7;const q={get v(){x=2;return 3}};x**=q.v;return x});C('valueOf **=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x**=q*1;return x});
C('member **=',()=>{const q={p:7};q.p**=++q.p;return q.p});C('index **=',()=>{const q=[7];let i=0;q[i]**=(q[0]=3,i=1,2);return q});C('private **=',()=>{class P{#a=7;r(){this.#a**=++this.#a;return this.#a}}return new P().r()});
C('const **=',()=>{const l=[];const c=7;try{c**=l.push(1)}catch(e){l.push(e.name)}return l});
C('local &=',()=>{let x=7;x&=++x;return x});C('seq &=',()=>{let x=7;const r=(x&=(x=3,2));return [x,r]});C('nest &=',()=>{let x=7;x&=x&=2;return x});
C('pattern &=',()=>{let x=7;x&=([x]=[2],3);return x});C('closure &=',()=>{let x=7;const f=()=>{x=2;return 3};x&=f();return x});C('later &=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x&=f();f=()=>{x=5;return 2}}return x});
C('captured &=',()=>{let x=7;(()=>{x&=++x})();return x});C('getter &=',()=>{let x=7;const q={get v(){x=2;return 3}};x&=q.v;return x});C('valueOf &=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x&=q*1;return x});
C('member &=',()=>{const q={p:7};q.p&=++q.p;return q.p});C('index &=',()=>{const q=[7];let i=0;q[i]&=(q[0]=3,i=1,2);return q});C('private &=',()=>{class P{#a=7;r(){this.#a&=++this.#a;return this.#a}}return new P().r()});
C('const &=',()=>{const l=[];const c=7;try{c&=l.push(1)}catch(e){l.push(e.name)}return l});
C('local |=',()=>{let x=7;x|=++x;return x});C('seq |=',()=>{let x=7;const r=(x|=(x=3,2));return [x,r]});C('nest |=',()=>{let x=7;x|=x|=2;return x});
C('pattern |=',()=>{let x=7;x|=([x]=[2],3);return x});C('closure |=',()=>{let x=7;const f=()=>{x=2;return 3};x|=f();return x});C('later |=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x|=f();f=()=>{x=5;return 2}}return x});
C('captured |=',()=>{let x=7;(()=>{x|=++x})();return x});C('getter |=',()=>{let x=7;const q={get v(){x=2;return 3}};x|=q.v;return x});C('valueOf |=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x|=q*1;return x});
C('member |=',()=>{const q={p:7};q.p|=++q.p;return q.p});C('index |=',()=>{const q=[7];let i=0;q[i]|=(q[0]=3,i=1,2);return q});C('private |=',()=>{class P{#a=7;r(){this.#a|=++this.#a;return this.#a}}return new P().r()});
C('const |=',()=>{const l=[];const c=7;try{c|=l.push(1)}catch(e){l.push(e.name)}return l});
C('local ^=',()=>{let x=7;x^=++x;return x});C('seq ^=',()=>{let x=7;const r=(x^=(x=3,2));return [x,r]});C('nest ^=',()=>{let x=7;x^=x^=2;return x});
C('pattern ^=',()=>{let x=7;x^=([x]=[2],3);return x});C('closure ^=',()=>{let x=7;const f=()=>{x=2;return 3};x^=f();return x});C('later ^=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x^=f();f=()=>{x=5;return 2}}return x});
C('captured ^=',()=>{let x=7;(()=>{x^=++x})();return x});C('getter ^=',()=>{let x=7;const q={get v(){x=2;return 3}};x^=q.v;return x});C('valueOf ^=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x^=q*1;return x});
C('member ^=',()=>{const q={p:7};q.p^=++q.p;return q.p});C('index ^=',()=>{const q=[7];let i=0;q[i]^=(q[0]=3,i=1,2);return q});C('private ^=',()=>{class P{#a=7;r(){this.#a^=++this.#a;return this.#a}}return new P().r()});
C('const ^=',()=>{const l=[];const c=7;try{c^=l.push(1)}catch(e){l.push(e.name)}return l});
C('local <<=',()=>{let x=7;x<<=++x;return x});C('seq <<=',()=>{let x=7;const r=(x<<=(x=3,2));return [x,r]});C('nest <<=',()=>{let x=7;x<<=x<<=2;return x});
C('pattern <<=',()=>{let x=7;x<<=([x]=[2],3);return x});C('closure <<=',()=>{let x=7;const f=()=>{x=2;return 3};x<<=f();return x});C('later <<=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x<<=f();f=()=>{x=5;return 2}}return x});
C('captured <<=',()=>{let x=7;(()=>{x<<=++x})();return x});C('getter <<=',()=>{let x=7;const q={get v(){x=2;return 3}};x<<=q.v;return x});C('valueOf <<=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x<<=q*1;return x});
C('member <<=',()=>{const q={p:7};q.p<<=++q.p;return q.p});C('index <<=',()=>{const q=[7];let i=0;q[i]<<=(q[0]=3,i=1,2);return q});C('private <<=',()=>{class P{#a=7;r(){this.#a<<=++this.#a;return this.#a}}return new P().r()});
C('const <<=',()=>{const l=[];const c=7;try{c<<=l.push(1)}catch(e){l.push(e.name)}return l});
C('local >>=',()=>{let x=7;x>>=++x;return x});C('seq >>=',()=>{let x=7;const r=(x>>=(x=3,2));return [x,r]});C('nest >>=',()=>{let x=7;x>>=x>>=2;return x});
C('pattern >>=',()=>{let x=7;x>>=([x]=[2],3);return x});C('closure >>=',()=>{let x=7;const f=()=>{x=2;return 3};x>>=f();return x});C('later >>=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x>>=f();f=()=>{x=5;return 2}}return x});
C('captured >>=',()=>{let x=7;(()=>{x>>=++x})();return x});C('getter >>=',()=>{let x=7;const q={get v(){x=2;return 3}};x>>=q.v;return x});C('valueOf >>=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x>>=q*1;return x});
C('member >>=',()=>{const q={p:7};q.p>>=++q.p;return q.p});C('index >>=',()=>{const q=[7];let i=0;q[i]>>=(q[0]=3,i=1,2);return q});C('private >>=',()=>{class P{#a=7;r(){this.#a>>=++this.#a;return this.#a}}return new P().r()});
C('const >>=',()=>{const l=[];const c=7;try{c>>=l.push(1)}catch(e){l.push(e.name)}return l});
C('local >>>=',()=>{let x=7;x>>>=++x;return x});C('seq >>>=',()=>{let x=7;const r=(x>>>=(x=3,2));return [x,r]});C('nest >>>=',()=>{let x=7;x>>>=x>>>=2;return x});
C('pattern >>>=',()=>{let x=7;x>>>=([x]=[2],3);return x});C('closure >>>=',()=>{let x=7;const f=()=>{x=2;return 3};x>>>=f();return x});C('later >>>=',()=>{let x=7,f=()=>1;for(let i=0;i<2;i++){x>>>=f();f=()=>{x=5;return 2}}return x});
C('captured >>>=',()=>{let x=7;(()=>{x>>>=++x})();return x});C('getter >>>=',()=>{let x=7;const q={get v(){x=2;return 3}};x>>>=q.v;return x});C('valueOf >>>=',()=>{let x=7;const q={valueOf(){x=2;return 3}};x>>>=q*1;return x});
C('member >>>=',()=>{const q={p:7};q.p>>>=++q.p;return q.p});C('index >>>=',()=>{const q=[7];let i=0;q[i]>>>=(q[0]=3,i=1,2);return q});C('private >>>=',()=>{class P{#a=7;r(){this.#a>>>=++this.#a;return this.#a}}return new P().r()});
C('const >>>=',()=>{const l=[];const c=7;try{c>>>=l.push(1)}catch(e){l.push(e.name)}return l});
let top7=7;top7+=++top7;L('global',top7);
C('arguments',()=>new Function('x','x+=(arguments[0]=3,2);return x')(7));
C('const logical',()=>{const c=7,n=null;const r=[c||=2,c??=2,n&&=2];try{c&&=2}catch(e){r.push(e.name)}return r});
C('global getter',()=>{let x=1;Object.defineProperty(globalThis,'getterOfX',{get(){x=5;return 1},configurable:true});const a=x+getterOfX;x=1;x+=getterOfX;return [a,x]});
C('spilled',()=>{let m0=0;let m1=1;let m2=2;let m3=3;let m4=4;let m5=5;let m6=6;let m7=7;let m8=8;let m9=9;let m10=10;let m11=11;let m12=12;let m13=13;let m14=14;let m15=15;let m16=16;let m17=17;let m18=18;let m19=19;let m20=20;let m21=21;let m22=22;let m23=23;let m24=24;let m25=25;let m26=26;let m27=27;let m28=28;let m29=29;let m30=30;let m31=31;let m32=32;let m33=33;let m34=34;let m35=35;let m36=36;let m37=37;let m38=38;let m39=39;let m40=40;let m41=41;let m42=42;let m43=43;let m44=44;let m45=45;let m46=46;let m47=47;let m48=48;let m49=49;let m50=50;let m51=51;let m52=52;let m53=53;let m54=54;let m55=55;let m56=56;let m57=57;let m58=58;let m59=59;let m60=60;let m61=61;let m62=62;let m63=63;let m64=64;let m65=65;let m66=66;let m67=67;let m68=68;let m69=69;let m70=70;let m71=71;let m72=72;let m73=73;let m74=74;let m75=75;let m76=76;let m77=77;let m78=78;let m79=79;let m80=80;let m81=81;let m82=82;let m83=83;let m84=84;let m85=85;let m86=86;let m87=87;let m88=88;let m89=89;let m90=90;let m91=91;let m92=92;let m93=93;let m94=94;let m95=95;let m96=96;let m97=97;let m98=98;let m99=99;let m100=100;let m101=101;let m102=102;let m103=103;let m104=104;let m105=105;let m106=106;let m107=107;let m108=108;let m109=109;let m110=110;let m111=111;let m112=112;let m113=113;let m114=114;let m115=115;let m116=116;let m117=117;let m118=118;let m119=119;let m120=120;let m121=121;let m122=122;let m123=123;let m124=124;let m125=125;let m126=126;let m127=127;let m128=128;let m129=129;let m130=130;let m131=131;let m132=132;let m133=133;let m134=134;let m135=135;let m136=136;let m137=137;let m138=138;let m139=139;let m140=140;let m141=141;let m142=142;let m143=143;let m144=144;let m145=145;let m146=146;let m147=147;let m148=148;let m149=149;let m150=150;let m151=151;let m152=152;let m153=153;let m154=154;let m155=155;let m156=156;let m157=157;let m158=158;let m159=159;let m160=160;let m161=161;let m162=162;let m163=163;let m164=164;let m165=165;let m166=166;let m167=167;let m168=168;let m169=169;let m170=170;let m171=171;let m172=172;let m173=173;let m174=174;let m175=175;let m176=176;let m177=177;let m178=178;let m179=179;let m180=180;let m181=181;let m182=182;let m183=183;let m184=184;let m185=185;let m186=186;let m187=187;let m188=188;let m189=189;let m190=190;let m191=191;let m192=192;let m193=193;let m194=194;let m195=195;let m196=196;let m197=197;let m198=198;let m199=199;let m200=200;let m201=201;let m202=202;let m203=203;let m204=204;let m205=205;let m206=206;let m207=207;let m208=208;let m209=209;let m210=210;let m211=211;let m212=212;let m213=213;let m214=214;let m215=215;let m216=216;let m217=217;let m218=218;let m219=219;let m220=220;let m221=221;let m222=222;let m223=223;let m224=224;let m225=225;let m226=226;let m227=227;let m228=228;let m229=229;let m230=230;let m231=231;let m232=232;let m233=233;let m234=234;let m235=235;let m236=236;let m237=237;let m238=238;let m239=239;let m240=240;let m241=241;let m242=242;let m243=243;let m244=244;let m245=245;let m246=246;let m247=247;let m248=248;let m249=249;let m250=250;let m251=251;let m252=252;let m253=253;let m254=254;let m255=255;let m256=256;let m257=257;let m258=258;let m259=259;m259+=++m259;m3+=++m3;return [m259,m3]});
const main=async()=>{let x=1;const f=async()=>{x=10;return 1};x+=await f();L('await',x);let y=1;y+=await (y=5,2);L('await own',y);
function*g(){let z=1;const k=()=>{z=50};z+=yield k;yield z;let w=1;w+=(w=9,yield 0);yield w}const i=g();i.next().value();L('yield',i.next(2).value);i.next();L('yield own',i.next(3).value);
const sum=async(t)=>{let n=0;const add=async v=>{n+=await v};await Promise.all(t.map(add));return n};L('racing',await sum([1,2,3]))};
const done=main();
await done;
const want = [
  "local += 15",
  "seq += 9,9",
  "nest += 16",
  "pattern += 10",
  "closure += 10",
  "later += 10",
  "captured += 15",
  "getter += 10",
  "valueOf += 10",
  "member += 15",
  "index += 9",
  "private += 15",
  "const += 1,TypeError",
  "local -= -1",
  "seq -= 5,5",
  "nest -= 2",
  "pattern -= 4",
  "closure -= 4",
  "later -= 4",
  "captured -= -1",
  "getter -= 4",
  "valueOf -= 4",
  "member -= -1",
  "index -= 5",
  "private -= -1",
  "const -= 1,TypeError",
  "local *= 56",
  "seq *= 14,14",
  "nest *= 98",
  "pattern *= 21",
  "closure *= 21",
  "later *= 14",
  "captured *= 56",
  "getter *= 21",
  "valueOf *= 21",
  "member *= 56",
  "index *= 14",
  "private *= 56",
  "const *= 1,TypeError",
  "local /= 0.875",
  "seq /= 3.5,3.5",
  "nest /= 2",
  "pattern /= 2.3333333333333335",
  "closure /= 2.3333333333333335",
  "later /= 3.5",
  "captured /= 0.875",
  "getter /= 2.3333333333333335",
  "valueOf /= 2.3333333333333335",
  "member /= 0.875",
  "index /= 3.5",
  "private /= 0.875",
  "const /= 1,TypeError",
  "local %= 7",
  "seq %= 1,1",
  "nest %= 0",
  "pattern %= 1",
  "closure %= 1",
  "later %= 0",
  "captured %= 7",
  "getter %= 1",
  "valueOf %= 1",
  "member %= 7",
  "index %= 1",
  "private %= 7",
  "const %= 1,TypeError",
  "local **= 5764801",
  "seq **= 49,49",
  "nest **= 2.5692357752105887e+41",
  "pattern **= 343",
  "closure **= 343",
  "later **= 49",
  "captured **= 5764801",
  "getter **= 343",
  "valueOf **= 343",
  "member **= 5764801",
  "index **= 49",
  "private **= 5764801",
  "const **= 1,TypeError",
  "local &= 0",
  "seq &= 2,2",
  "nest &= 2",
  "pattern &= 3",
  "closure &= 3",
  "later &= 0",
  "captured &= 0",
  "getter &= 3",
  "valueOf &= 3",
  "member &= 0",
  "index &= 2",
  "private &= 0",
  "const &= 1,TypeError",
  "local |= 15",
  "seq |= 7,7",
  "nest |= 7",
  "pattern |= 7",
  "closure |= 7",
  "later |= 7",
  "captured |= 15",
  "getter |= 7",
  "valueOf |= 7",
  "member |= 15",
  "index |= 7",
  "private |= 15",
  "const |= 1,TypeError",
  "local ^= 15",
  "seq ^= 5,5",
  "nest ^= 2",
  "pattern ^= 4",
  "closure ^= 4",
  "later ^= 4",
  "captured ^= 15",
  "getter ^= 4",
  "valueOf ^= 4",
  "member ^= 15",
  "index ^= 5",
  "private ^= 15",
  "const ^= 1,TypeError",
  "local <<= 1792",
  "seq <<= 28,28",
  "nest <<= 1879048192",
  "pattern <<= 56",
  "closure <<= 56",
  "later <<= 56",
  "captured <<= 1792",
  "getter <<= 56",
  "valueOf <<= 56",
  "member <<= 1792",
  "index <<= 28",
  "private <<= 1792",
  "const <<= 1,TypeError",
  "local >>= 0",
  "seq >>= 1,1",
  "nest >>= 3",
  "pattern >>= 0",
  "closure >>= 0",
  "later >>= 0",
  "captured >>= 0",
  "getter >>= 0",
  "valueOf >>= 0",
  "member >>= 0",
  "index >>= 1",
  "private >>= 0",
  "const >>= 1,TypeError",
  "local >>>= 0",
  "seq >>>= 1,1",
  "nest >>>= 3",
  "pattern >>>= 0",
  "closure >>>= 0",
  "later >>>= 0",
  "captured >>>= 0",
  "getter >>>= 0",
  "valueOf >>>= 0",
  "member >>>= 0",
  "index >>>= 1",
  "private >>>= 0",
  "const >>>= 1,TypeError",
  "global 15",
  "arguments 9",
  "const logical 7,7,,TypeError",
  "global getter 2,2",
  "spilled 519,7",
  "await 2",
  "await own 3",
  "yield 3",
  "yield own 4",
  "racing 3",
];
const bad = [];
for (let i = 0; i < Math.max(got.length, want.length); i++) {
  if (got[i] !== want[i]) bad.push(`got ${got[i]}, want ${want[i]}`);
}
bad.length ? bad.join(' | ') : 'ok';
