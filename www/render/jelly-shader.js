const POSE = `
uniform vec2 viewport;
uniform float uSize, uTime;
uniform bool uReduced, uWorldCells, uIncludeObserved;
uniform highp sampler2D uFishState;
void resolveCell(out vec4 c,out vec4 p,out vec4 m){
  c=cell;p=params;m=motion;
  if(uWorldCells){
    int row=int(cell.x);
    ivec2 address=ivec2((row%128)*2,row/128);
    vec4 state=texelFetch(uFishState,address,0);
    p.x=state.z;
    float dx=mod(state.x+state.z*cell.z+500.,1000.)-500.;
    c.xy=vec2(dx*uSize+viewport.x*.5,state.y+cell.w*uSize);
    if(state.w<.5 || (state.w>1.5&&!uIncludeObserved) ||
       c.x<=-2.*uSize || c.x>=viewport.x+uSize || c.y<=-2.*uSize || c.y>=viewport.y+uSize){
      c.xy=vec2(-100000.); return;
    }
    m=texelFetch(uFishState,address+ivec2(1,0),0);
  }
}
struct Pose { vec2 offset; vec2 scale; float rotation; float sheen; vec2 ink; };
Pose pose(vec2 local, vec4 params, vec4 shape, vec4 motion){
  Pose p=Pose(vec2(0),vec2(1),0.,.2,vec2(0));
  if(uReduced || params.w>0.)return p;
  float facing=params.x,phase=params.y;
  float wave=sin(uTime*2.65+phase-local.x*.62+local.y*.13);
  float breath=sin(uTime*1.3+phase)*.009;
  p.scale=vec2(1.+wave*.035+breath,1.-wave*.03-breath);
  p.offset=vec2(sin(uTime*2.1+phase-local.x*.62)*.008*facing,wave*.018);
  p.rotation=wave*.022*facing;
  p.sheen=.2+.08*sin(uTime*.85+phase-local.x*.14);
  bool vertical=motion.w!=0.;
  float span=vertical?shape.w-shape.z:shape.y-shape.x;
  float tail=span>0.?clamp((vertical?(motion.w<0.?local.y-shape.z:shape.w-local.y):shape.y-local.x)/span,0.,1.):.5;
  float clock=motion.x*3.15+phase,w=sin(clock-tail*2.6);
  float bend=clamp((w*(.012+.063*tail*tail)+sin(clock*.5)*.01)*motion.y,-.08,.08);
  float thrust=sin(clock)*.01*motion.y;
  p.ink=vertical?vec2(bend,thrust*motion.w):vec2(thrust*facing,bend);
  p.offset+=p.ink;
  p.rotation+=w*.045*motion.y*facing;
  p.scale*=vec2(1.-motion.z*.025,1.+motion.z*.02);
  return p;
}
vec2 quad(){return vec2(float(gl_VertexID&1),float(gl_VertexID>>1));}
vec4 project(vec2 p){return vec4(p/viewport*vec2(2.,-2.)+vec2(-1.,1.),0.,1.);}
`;
const ATTRIBUTES = `
layout(location=0) in vec4 cell; // screen position, local coordinates
layout(location=1) in vec4 tint;
layout(location=2) in vec4 params; // facing, phase, eye glow, static
layout(location=3) in vec4 shape;
layout(location=4) in vec4 motion; // swimTime, activity, turn, vertical sign
layout(location=5) in vec4 uv;
layout(location=6) in vec2 atlas; // pad ratio, page
`;
const BEAD_VERTEX = `
out vec2 point;
out vec4 color;
out float eye, sheen;
void main(){
  vec4 c,par,m;resolveCell(c,par,m);
  if(c.x < -99999.){gl_Position=vec4(-3.,-3.,0.,1.);return;}
  Pose p=pose(c.zw,par,shape,m);
  point=(quad()-.5)*1.6;
  vec2 d=point*p.scale;
  mat2 rotation=mat2(cos(p.rotation),sin(p.rotation),-sin(p.rotation),cos(p.rotation));
  gl_Position=project(c.xy+uSize*(vec2(.5)+p.offset+rotation*d));
  color=tint;eye=par.z;sheen=p.sheen;
}`;
export const JELLY_BEAD_VERTEX = '#version 300 es\nprecision highp float;\n'+ATTRIBUTES+POSE+BEAD_VERTEX;
export const SCENE_BEAD_VERTEX = JELLY_BEAD_VERTEX;
export const JELLY_INK_VERTEX = '#version 300 es\nprecision highp float;\n'+ATTRIBUTES+POSE+`
out vec2 texCoord;
out float alpha;
flat out int page;
void main(){
  vec4 c,par,m;resolveCell(c,par,m);
  if(c.x < -99999.){gl_Position=vec4(-3.,-3.,0.,1.);return;}
  Pose p=pose(c.zw,par,shape,m);
  vec2 q=quad();
  gl_Position=project(c.xy+uSize*(p.ink-atlas.x+q*(1.+2.*atlas.x)));
  texCoord=mix(uv.xy,uv.zw,q);alpha=tint.a;page=int(atlas.y);
}`;

const FRAGMENT_COMMON = `#version 300 es
precision highp float;
in vec2 point;
in vec4 color;
uniform float uSize;
in float eye,sheen;
out vec4 outputColor;
vec4 premul(vec3 rgb,float a){return vec4(rgb*a,a);}
vec4 over(vec4 a,vec4 b){return a+b*(1.-a.a);}
vec3 tint(vec3 rgb,float t){return mix(color.rgb,rgb/255.,t);}
float disk(vec2 p,float r){float d=length(p);float aa=max(fwidth(d),.001);return 1.-smoothstep(r-aa*.5,r+aa*.5,d);}
float ellipse(vec2 p,vec2 radius,float angle){
  float c=cos(angle),s=sin(angle);
  return disk((mat2(c,-s,s,c)*p)/radius,1.);
}
float arc(vec2 p,float r,float width,float start,float end){
  float a=atan(p.y,p.x);if(a<0.)a+=6.2831853;
  float d=abs(length(p)-r),aa=max(fwidth(d),.001);
  return (1.-smoothstep(width*.5-aa*.5,width*.5+aa*.5,d))*step(start,a)*step(a,end);
}
// Parameter of the radial gradient between a displaced inner and outer circle.
float radial(vec2 p,vec2 inner,float r0,vec2 outer,float r1){
  vec2 q=p-inner,d=outer-inner;float dr=r1-r0;
  float a=dot(d,d)-dr*dr,b=-2.*(dot(q,d)+r0*dr),c=dot(q,q)-r0*r0;
  return clamp((-b-sqrt(max(0.,b*b-4.*a*c)))/(2.*a),0.,1.);
}
`;
export const JELLY_BEAD_FRAGMENT = FRAGMENT_COMMON+`
void main(){
  vec2 p=point;float coverage=disk(p,.43),r=length(p);
  vec4 result=premul(tint(vec3(210,250,255),.25),eye*.16*(1.-smoothstep(.35,.65,r)));
  result=over(premul(vec3(0,18,32)/255.,.25*(1.-smoothstep(.38,.56,length(p-vec2(.018,.035))))),result);
  float t=radial(p,vec2(-.15,-.18),.025,vec2(0),.43);
  vec4 a=premul(tint(vec3(230,252,255),.35),.52),b=premul(tint(vec3(170,226,245),.12),.30);
  vec4 c=premul(tint(vec3(70,145,180),.08),.27),d=premul(tint(vec3(10,55,80),.32),.60);
  vec4 body=t<.35?mix(a,b,t/.35):t<.75?mix(b,c,(t-.35)/.4):mix(c,d,(t-.75)/.25);
  result=over(body*coverage,result);
  result=over(premul(tint(vec3(205,248,255),.35),.22*ellipse(p-vec2(.06,.22),vec2(.28,.09),-.24)*coverage),result);
  result=over(premul(vec3(226,255,255)/255.,.38*arc(p,.418,max(.6/uSize,.018),3.29867,5.59203)),result);
  result=over(premul(tint(vec3(210,255,250),.4),.3*arc(p,.405,max(.6/uSize,.018),.21991,2.10487)),result);
  result=over(premul(vec3(239,255,255)/255.,.55*ellipse(p+vec2(.20,.25),vec2(.10,.035),-.45)),result);
  float shine=radial(p,vec2(-.18,-.25),0.,vec2(-.12,-.17),.29);
  float shineAlpha=shine<.5?mix(.8,.2,shine*2.):mix(.2,0.,(shine-.5)*2.);
  vec3 shineColor=mix(vec3(240,255,255),vec3(195,240,255),min(1.,shine*2.))/255.;
  result=over(premul(shineColor,sheen*shineAlpha*disk(p,.4)),result);
  outputColor=result*color.a;
}`;
export const SCENE_BEAD_FRAGMENT = FRAGMENT_COMMON+`
void main(){
  vec2 p=point;float r=length(p),face=disk(p,.43);
  vec4 result=premul(color.rgb,.2*eye*(1.-smoothstep(.35,.65,r)));
  result=over(premul(vec3(0,8,16)/255.,.5*(1.-smoothstep(.37,.6,length(p-vec2(.035,.065))))),result);
  vec3 side=mix(tint(vec3(14,34,46),.72),tint(vec3(3,15,24),.82),clamp((p.y+.43)/.86,0.,1.));
  result=over(premul(side,disk(p-vec2(0,.045),.43)),result);
  float t=clamp((p.x+p.y+.86)/1.72,0.,1.);
  vec3 c=t<.4?mix(tint(vec3(215,240,245),.27),tint(vec3(18,47,62),.50),t/.4):mix(tint(vec3(18,47,62),.50),tint(vec3(6,25,38),.75),(t-.4)/.6);
  result=over(premul(c,face),result);
  result=over(premul(vec3(235,255,255)/255.,.28*arc(p,.412,max(.65/uSize,.025),3.39292,5.59203)),result);
  float f=clamp((r-.12)/.23,0.,1.);
  result=over(premul(mix(vec3(13,44,61),vec3(16,50,68),min(1.,f/.72))/255.,1.-smoothstep(.72,1.,f)),result);
  outputColor=result*color.a;
}`;

export const JELLY_LINK_VERTEX = '#version 300 es\nprecision highp float;\n'+ATTRIBUTES+POSE+`
out vec2 point;
out vec4 color;
out float segment,radius;
void main(){
  vec4 c,par,m;resolveCell(c,par,m);
  if(c.x < -99999.){gl_Position=vec4(-3.,-3.,0.,1.);return;}
  vec2 delta=uv.xy;
  vec2 a=pose(c.zw,par,shape,m).offset;
  vec2 b=vec2(delta.x*par.x,delta.y)+pose(c.zw+delta,par,shape,m).offset;
  vec2 axis=normalize(b-a),normal=vec2(-axis.y,axis.x);
  float diag=abs(delta.x*delta.y);
  radius=mix(.085,.06,diag);
  segment=max(0.,length(b-a)-.76);
  vec2 q=quad();
  point=vec2(-radius-.03+q.x*(segment+2.*radius+.06),(q.y-.5)*(2.*radius+.06));
  gl_Position=project(c.xy+uSize*(vec2(.5)+a+axis*(.38+point.x)+normal*point.y));
  color=vec4(mix(tint.rgb,vec3(185,235,247)/255.,.2),mix(.14,.075,diag)*tint.a);
}`;
export const JELLY_LINK_FRAGMENT = `#version 300 es
precision highp float;
in vec2 point;in vec4 color;in float segment,radius;out vec4 outputColor;
void main(){
  float d=length(vec2(point.x-clamp(point.x,0.,segment),point.y));
  float aa=max(fwidth(d),.002),a=color.a*(1.-smoothstep(radius-aa*.5,radius+aa*.5,d));
  outputColor=vec4(color.rgb*a,a);
}`;
