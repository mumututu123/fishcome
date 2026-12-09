import { GLResources, captureBindings, uniforms } from './gl-resources.js';
import { WORLD_WIDTH, wrapX } from '../geography.js';

const TAU = Math.PI * 2, FOCAL = 59, PITCH = .26;
const BANDS = [0, 2, 5, 9, 15, 24, 36, 53, 75, 101, 132];
const STEP = 2, COLUMNS = WORLD_WIDTH / STEP;
const ROCK_STEP = 10, ROCK_COLUMNS = WORLD_WIDTH / ROCK_STEP;
const mix = (a,b,t) => a + (b-a)*t;
const clamp = (v,a,b) => Math.max(a,Math.min(b,v));
const rgb = (r,g,b) => [Math.round(r)/255, Math.round(g)/255, Math.round(b)/255];
function random(seed) {
  let word = Math.imul(seed ^ (seed >>> 16), 0x45d9f3b);
  word = Math.imul(word ^ (word >>> 16), 0x45d9f3b);
  return ((word ^ (word >>> 16)) >>> 0) / 4294967296;
}

function groundHeight(x, z, floor) {
  const phase = x / WORLD_WIDTH * TAU;
  const ridge = (3.4 * Math.sin(phase * 17 + z * .085) + 2.1 * Math.cos(phase * 29 - z * .18)
    + .85 * Math.sin(phase * 89 + z * .29)) * Math.min(1, z / 15);
  return mix(floor[x], 84, Math.min(.86, z / 120)) + ridge
    + Math.sin(phase * 8 + z * .1) * Math.min(8, z * .29);
}

function rockMesh(column, z, band, heights) {
  const seed = column + band * ROCK_COLUMNS + 310;
  const x = column * ROCK_STEP + 1 + random(seed * 11) * 8;
  const cell = Math.floor(x / STEP), next = (cell + 1) % COLUMNS;
  const fraction = x / STEP - cell;
  const near = mix(heights[band][cell], heights[band][next], fraction);
  const far = mix(heights[band + 1][cell], heights[band + 1][next], fraction);
  const y = mix(near, far, (z - BANDS[band]) / (BANDS[band + 1] - BANDS[band]));
  const width = .65 + 3.2 * random(seed * 13) ** 2.2;
  const depth = Math.min(z / 2, width * (.52 + .47 * random(seed * 23)));
  const height = width * (.52 + .58 * random(seed * 31));
  const tilt = random(seed * 37) * TAU;
  const size = 5;
  const rim = Array.from({ length: size }, (_, i) => {
    const angle = tilt + i * TAU / size;
    const shape = .75 + .31 * random(seed * 83 + i);
    return { x: Math.cos(angle) * width * shape, y: (random(seed + 5 * i) - .5) * height * .24, z: Math.sin(angle) * depth * shape };
  });
  const crest = rim.map((p, i) => ({
    x: p.x * .43 + width * (random(seed * 41) - .63),
    y: -height * (.8 + .26 * random(seed * 53 + i)),
    z: p.z * .45 - depth * .1,
  }));
  const fog = Math.min(.9, z / 109);
  const color = light => rgb(mix(32 + 77 * light, 16, fog), mix(53 + 63 * light, 55, fog), mix(55 + 44 * light, 76, fog));
  const faces = rim.map((a, i) => {
    const b = rim[(i + 1) % size], light = clamp(.48 - (a.x + b.x) / width * .20 + (a.z + b.z) / depth * .17, 0, 1);
    return { points: [a, b, crest[(i + 1) % size], crest[i]], depth: a.z + b.z, color: color(light) };
  });
  faces.sort((a, b) => b.depth - a.depth);
  faces.splice(2, 0, { points: crest, color: color(.86) });
  return { x, y, z, width, height, faces };
}

function buildTerrain(depths) {
  const floor = Float32Array.from(depths);
  const heights = BANDS.map(z => Float32Array.from({ length: COLUMNS }, (_, i) => groundHeight(i * STEP, z, floor)));
  const bands = BANDS.slice(1).map((far, band) => {
    const near = BANDS[band], fog = Math.min(.96, (near + far) / 235);
    const palette = Array.from({ length: 8 }, (_, shade) => rgb(
      mix(41 + shade * 6, 13, fog),
      mix(63 + shade * 5, 55, fog),
      mix(61 + shade * 4, 80, fog),
    ));
    const grades = Uint8Array.from({ length: COLUMNS }, (_, i) => {
      const next = (i + 1) % COLUMNS;
      const dx = (heights[band][next] + heights[band + 1][next] - heights[band][i] - heights[band + 1][i]) / (2 * STEP);
      const dz = (heights[band + 1][i] - heights[band][i]) / (far - near);
      return clamp(Math.round(3.7 + 2.9 * dx - 1.7 * dz + 1.3 * (random(821 * band + 123 * i) - .5)), 0, 7);
    });
    const rocks = Array.from({ length: ROCK_COLUMNS }, (_, column) => {
      const roll = random(77 * (column + ROCK_COLUMNS * band) + 37);
      return roll < .58 ? rockMesh(column, mix(near, far, .24 + roll * .92), band, heights) : null;
    });
    return { near, far, palette, grades, rocks };
  });
  return { floor, heights, bands };
}


const MESH_VERTEX = `#version 300 es
precision highp float;
layout(location=0) in vec3 position;
layout(location=1) in vec3 tint;
layout(location=2) in vec2 materialDepth;
uniform vec2 uViewport, uCamera;
uniform float uSize, uWorldShift;
out vec3 color;
flat out float material;
out float altitude;
void main() {
  float s=uSize*59./(59.+position.z);
  vec2 p=uViewport*.5+vec2(position.x+uWorldShift-uCamera.x,position.y-uCamera.y-.26*position.z)*s;
  if(position.y>1000.) p.y=uViewport.y+1.;
  gl_Position=vec4(p/uViewport*vec2(2.,-2.)+vec2(-1.,1.),materialDepth.y,1.);
  color=tint; material=materialDepth.x; altitude=(p.y-uViewport.y*.5)/uSize+uCamera.y;
}`;
const MESH_FRAGMENT = `#version 300 es
precision highp float;
in vec3 color; flat in float material; in float altitude; out vec4 outColor;
void main(){
  float t=clamp((altitude-70.)/40.,0.,1.);
  vec3 ground=t<.52?mix(vec3(56,83,79),vec3(34,47,51),t/.52):mix(vec3(34,47,51),vec3(8,29,42),(t-.52)/.48);
  outColor=vec4(material==1.?ground/255.:color,1.);
}`;
const FX_VERTEX = `#version 300 es
precision highp float;
layout(location=0) in vec4 a;
layout(location=1) in vec4 b;
uniform vec2 uViewport,uCamera;
uniform float uSize,uTime,uWorldShift;
uniform int uPass;
out vec2 uv;
out float opacity;
vec2 corner(){return vec2(float(gl_VertexID&1),float(gl_VertexID>>1));}
void main(){
  uv=corner(); opacity=1.;
  float surface=uViewport.y*.5-uCamera.y*uSize;
  vec2 p=uv*uViewport;
  if(uPass==1){ // surface haze
    p=vec2(uViewport.x*.5+(a.x+uWorldShift-uCamera.x)*uSize,surface+9.*uSize)+(uv-.5)*vec2(60.,44.)*uSize;
  }else if(uPass==2){ // shafts
    float x=uViewport.x*.5+(a.x+uWorldShift-uCamera.x+sin(uTime*.19+a.y)*.83)*uSize;
    float lean=.32+.1*cos(a.y+uTime*.13);
    p=vec2(x+(uv.x-.5)*a.w*uSize+uv.y*a.z*uSize*lean,surface+uv.y*a.z*uSize);
    opacity=.52+.23*sin(a.y+uTime*.21);
  }else if(uPass==3){ // caustics
    p=vec2(uv.x*uViewport.x,surface+uv.y*5.15*uSize);
  }else if(uPass==4){ // surface wave strip, generated from vertex ids
    float x=float(gl_VertexID/2)*5.;
    float phase=(uCamera.x+(x-uViewport.x*.5)/uSize)*6.283185307/1000.;
    float wave=(.09+.05*sin(phase*218.+uTime*.95)+.04*cos(phase*137.-uTime*.73))*uSize;
    p=vec2(x,surface+wave+(float(gl_VertexID&1)-.5)*clamp(uSize*.065,1.,2.2));
  }else if(uPass==5){ // drifting motes
    float s=uSize*59./(59.+a.z);
    vec2 center=uViewport*.5+vec2(a.x+uWorldShift-uCamera.x+.41*sin(uTime*.37+a.w*6.2831853),a.w*87.+.21*cos(uTime*.43+b.x*6.2831853)-uCamera.y-.26*a.z)*s;
    float radius=clamp(s*(.022+b.x*.062),.5,2.15);
    vec2 d=(uv-.5)*2.3*radius*vec2(1.,.69);
    p=center+mat2(.932,-.362,.362,.932)*d;
    opacity=(.16+b.x*.33)*(1.-a.z/23.*.23);
  }else if(uPass==7){ // rock contact shadow
    float s=uSize*59./(59.+a.z);
    p=uViewport*.5+vec2(a.x+uWorldShift-uCamera.x,a.y-uCamera.y-.26*a.z)*s;
    p+=(uv*vec2(3.1,.66)-vec2(1.4,.27))*a.w*s;
    opacity=step(5.,a.w*s);
  }
  gl_Position=vec4(p/uViewport*vec2(2.,-2.)+vec2(-1.,1.),uPass==7?b.x:0.,1.);
}`;
const FX_FRAGMENT = `#version 300 es
precision highp float;
precision highp int;
uniform vec2 uViewport,uCamera;
uniform float uSize,uTime;
uniform int uPass;
in vec2 uv;
in float opacity;
out vec4 outColor;
float rnd(int seed){
  uint word=uint(seed);
  word=(word^(word>>16u))*0x45d9f3bu;
  word=(word^(word>>16u))*0x45d9f3bu;
  return float(word^(word>>16u))/4294967296.;
}
vec4 rgba(vec3 rgb,float a){return vec4(rgb/255.*a,a);}
void main(){
  float surface=uViewport.y*.5-uCamera.y*uSize;
  if(uPass==0){
    float d=(uv.y*uViewport.y-surface)/uSize; vec3 c;
    if(d<0.){
      float t=clamp((d+28.)/28.,0.,1.);
      c=t<.66?mix(vec3(7,26,49),vec3(24,61,85),t/.66):mix(vec3(24,61,85),vec3(82,149,156),(t-.66)/.34);
    }else{
      float t=clamp(d/100.,0.,1.);
      if(t<.22)c=mix(vec3(29,114,133),vec3(17,84,115),t/.22);
      else if(t<.53)c=mix(vec3(17,84,115),vec3(13,62,90),(t-.22)/.31);
      else if(t<.81)c=mix(vec3(13,62,90),vec3(8,44,72),(t-.53)/.28);
      else c=mix(vec3(8,44,72),vec3(7,29,52),(t-.81)/.19);
    }outColor=rgba(c,1.);
  }else if(uPass==1 || uPass==7){
    float a=max(0.,1.-length(uv-.5)*2.)*opacity;
    outColor=uPass==1?rgba(vec3(102,183,204),a*88./255.):rgba(vec3(2,14,32),a*165./255.);
  }else if(uPass==2){
    float v=uv.y,u=uv.x-.5,spread=.055+v*.38;
    float fade=pow(1.-v,1.75)*min(1.,.32+v*19.);
    float core=max(0.,1.-abs(u)/spread),fringe=.23*max(0.,1.-abs(u+.046)/(spread*1.1));
    outColor=rgba(vec3(142,225,217),opacity*fade*(pow(core,1.7)+fringe)*89./255.);
  }else if(uPass==3){
    float u=fract((uCamera.x+(uv.x-.5)*uViewport.x/uSize-sin(uTime*.24)*.62)/40.);
    float v=uv.y, phase=u*6.283185307;
    vec2 p=vec2(u*27.+.39*sin(phase*5.+v*8.)+.22*cos(phase*8.-v*11.),v*4.1+.36*sin(phase*6.-v*7.));
    ivec2 cell=ivec2(floor(p)); float n=1e9,s=1e9;
    for(int y=-1;y<=1;y++)for(int x=-1;x<=1;x++){
      ivec2 c=cell+ivec2(x,y); int seed=((c.x%27+27)%27)+c.y*27;
      vec2 d=vec2(c)+.15+.7*vec2(rnd(seed*83+17),rnd(seed*91+29))-p;
      float dist=dot(d,d); if(dist<n){s=n;n=dist;}else s=min(s,dist);
    }
    float edge=sqrt(s)-sqrt(n);
    outColor=rgba(vec3(177,250,230),(.78*exp(-18.*edge)+.22*exp(-4.*edge))*pow(1.-v,1.6)*159./255.*.55);
  }else if(uPass==4)outColor=rgba(vec3(185,247,228),140./255.);
  else if(uPass==5)outColor=rgba(vec3(176,237,223),opacity*(1.-smoothstep(.73,1.,length(uv-.5)*2.3)));
  else outColor=rgba(vec3(3,9,27),.4*clamp((length(uv-vec2(.5,.43))-.15)/.53,0.,1.));
}`;

function geometry(depths) {
  const { floor, heights, bands } = buildTerrain(depths), vertices=[], shadows=[];
  let layer=.96;
  const vertex=(p,color,kind=0)=>vertices.push(...p,...color,kind,layer);
  const polygon=(points,color,kind=0)=>{
    for(let i=1;i<points.length-1;i++) for(const p of [points[0],points[i],points[i+1]]) vertex(p,color,kind);
  };

  {
    // The union of the bands' projected silhouettes is the horizon.
    for(let band=0;band<BANDS.length;band++) for(let i=0;i<COLUMNS;i++){
      const z=BANDS[band], x=i*STEP, y=heights[band][i], next=heights[band][(i+1)%COLUMNS];
      polygon([[x,y,z],[x+STEP,next,z],[x+STEP,2000,z],[x,2000,z]],bands.at(-1).palette[3]);
    }
    layer=.94;
    for(let x=0;x<WORLD_WIDTH;x++) polygon([[x,floor[x],0],[x+1,floor[x],0],[x+1,2000,0],[x,2000,0]],[0,0,0],1);
  }
  for(let band=bands.length-1;band>=0;band--){
    const {near,far,palette,grades,rocks}=bands[band];
    layer=band*.16-.8;
    {
      for(let i=0;i<COLUMNS;i++){
        const x=i*STEP,next=(i+1)%COLUMNS;
        const y0=heights[band][i],y1=heights[band][next];
        const f0=heights[band+1][i],f1=heights[band+1][next],color=palette[grades[i]];
        if(near===0){
          const mid=(f0+f1)/2,step=floor[x+1];
          polygon([[x,y0,near],[x+1,y0,near],[x+1,mid,far],[x,f0,far]],color);
          polygon([[x+1,step,near],[x+2,step,near],[x+2,f1,far],[x+1,mid,far]],color);
        }else polygon([[x,y0,near],[x+STEP,y1,near],[x+STEP,f1,far],[x,f0,far]],color);
      }
    }
    const sorted=rocks.filter(Boolean).sort((a,b)=>b.z-a.z);
    for(const r of sorted) shadows.push(r.x,r.y,r.z,r.width,layer-.025,0,0,0);
    layer-=.05;
    {
      for(const r of sorted)for(const face of r.faces)polygon(face.points.map(p=>[r.x+p.x,r.y+p.y,r.z+p.z]),face.color);
    }
  }
  return {vertices:new Float32Array(vertices),shadows:new Float32Array(shadows)};
}

export class WebGL2Scene3D {
  #terrainBuildCount=0;
  get terrainBuildCount(){return this.#terrainBuildCount;}
  constructor(gl){
    this.gl=gl; this.resources=new GLResources(gl);
    const r=this.resources, restore=captureBindings(gl);
    try{
      this.meshProgram=r.program(MESH_VERTEX,MESH_FRAGMENT);
      this.fxProgram=r.program(FX_VERTEX,FX_FRAGMENT);
      this.meshUniforms=uniforms(gl,this.meshProgram,['uViewport','uCamera','uSize','uWorldShift']);
      this.fxUniforms=uniforms(gl,this.fxProgram,['uViewport','uCamera','uSize','uTime','uWorldShift','uPass']);
      this.quad=r.create('VertexArray');
      const haze=[],shafts=[],motes=[];
      for(let i=0;i<25;i++)haze.push(i*40+random(i+75)*12,0,0,0,0,0,0,0);
      for(let i=0;i<50;i++)shafts.push(i*20+13*random(i+803),random(i*67+11)*TAU,49+44*random(i*97+19),13+16*random(i*97+29),0,0,0,0);
      for(let layer=0;layer<3;layer++)for(let column=0;column<200;column++)for(let i=0;i<3;i++){
        const seed=column+241*layer,rx=random(seed*79+i*31+11),ry=random(seed*73+i*17+103);
        motes.push(column*5+rx*5,0,layer*23,ry,rx,0,0,0);
      }
      for(const [name,data] of [['haze',haze],['shafts',shafts],['motes',motes]]){
        this[name]=r.buffer([4,4],new Float32Array(data),true);this[name].count=data.length/8;
      }
    }catch(error){this.dispose();throw error;}
    finally{restore();}
  }
  updateTerrain(v){
    const hasIdentity=v.terrainSeed!==undefined || v.terrainCreatedAt!==undefined;
    const sameIdentity=hasIdentity&&this.seed===v.terrainSeed&&this.createdAt===v.terrainCreatedAt;
    if(this.terrain && (sameIdentity || (!hasIdentity && this.seed===undefined && this.createdAt===undefined &&
      (this.depths.length===v.terrainDepths.length && this.depths.every((n,i)=>n===v.terrainDepths[i])))))return;
    const gl=this.gl, resources=new GLResources(gl), restore=captureBindings(gl);
    try{
      const g=geometry(v.terrainDepths);
      const mesh=resources.buffer([3,3,2],g.vertices);
      const shadow=resources.buffer([4,4],g.shadows,true);shadow.count=g.shadows.length/8;
      this.terrainResources?.dispose();
      this.terrainResources=resources;this.terrain={mesh,shadow,range:{first:0,count:g.vertices.length/8}};
      this.seed=v.terrainSeed;this.createdAt=v.terrainCreatedAt;this.depths=Array.from(v.terrainDepths);
      this.#terrainBuildCount++;
    }catch(error){resources.dispose();throw error;}
    finally{restore();}
  }
  setup(v,time){
    this.size=v.cell*v.scale;this.width=v.width;this.height=v.height;
    this.x=wrapX(v.camera.x);this.y=v.camera.y;this.time=v.reducedMotion?0:(Number.isFinite(time)?time/1000:0);
    this.surface=this.height/2-this.y*this.size;this.calls=0;
  }
  use(program,u){
    const gl=this.gl;gl.useProgram(program);
    gl.uniform2f(u.uViewport,this.width,this.height);gl.uniform2f(u.uCamera,this.x,this.y);gl.uniform1f(u.uSize,this.size);
  }
  *copies(z=0,margin=0){
    const half=this.width/(2*this.size)*(59+z)/59;
    // Only copies whose projected world interval intersects the view.
    for(let i=Math.floor((this.x-half-margin)/WORLD_WIDTH);i<=Math.floor((this.x+half+margin)/WORLD_WIDTH);i++)yield i*WORLD_WIDTH;
  }
  fx(pass,batch=null,z=0,margin=0){
    const gl=this.gl,u=this.fxUniforms;this.use(this.fxProgram,u);
    gl.uniform1i(u.uPass,pass);gl.uniform1f(u.uTime,this.time);
    gl.bindVertexArray(batch?.vao??this.quad);
    if(batch){
      for(const shift of this.copies(z,margin)){gl.uniform1f(u.uWorldShift,shift);gl.drawArraysInstanced(gl.TRIANGLE_STRIP,0,4,batch.count);this.calls++;}
    }else{
      gl.drawArrays(gl.TRIANGLE_STRIP,0,pass===4?2*(Math.ceil(this.width/5)+1):4);this.calls++;
    }
  }
  mesh(range,z=132,margin=0){
    const gl=this.gl,u=this.meshUniforms;this.use(this.meshProgram,u);gl.bindVertexArray(this.terrain.mesh.vao);
    for(const shift of this.copies(z,margin)){gl.uniform1f(u.uWorldShift,shift);gl.drawArrays(gl.TRIANGLES,range.first,range.count);this.calls++;}
  }
  drawBackdrop(v){
    this.setup(v,0);this.updateTerrain(v);
    this.fx(0);
    if(this.surface<this.height){
      if(this.surface+31*this.size>0)this.fx(1,this.haze,0,34);
      if(this.height/2+(59-this.y-.26*132)*this.size*59/(59+132)<=this.height){
        const gl=this.gl,depth=gl.isEnabled(gl.DEPTH_TEST),mask=gl.getParameter(gl.DEPTH_WRITEMASK),func=gl.getParameter(gl.DEPTH_FUNC);
        try {
          // The static mesh encodes the original painter order in depth.
          // One opaque draw per periodic copy, followed by instanced shadows
          // which pass only where their own (or farther) terrain is visible.
          gl.enable(gl.DEPTH_TEST);gl.depthFunc(gl.LEQUAL);gl.depthMask(true);
          gl.clear(gl.DEPTH_BUFFER_BIT);
          this.mesh(this.terrain.range,132,12);
          gl.depthMask(false);
          this.fx(7,this.terrain.shadow,132,12);
        } finally {
          gl.depthMask(mask??true);
          if(func!=null)gl.depthFunc(func);
          if(!depth)gl.disable(gl.DEPTH_TEST);
        }
      }
      this.fx(6);
    }
    return this.calls;
  }
  drawWaterLight(v,now=0){
    this.setup(v,now);
    if(this.surface>=this.height)return 0;
    const gl=this.gl,was=gl.isEnabled(gl.SCISSOR_TEST),box=gl.getParameter(gl.SCISSOR_BOX);
    try{
      gl.enable(gl.SCISSOR_TEST);
      const dpr=v.dpr??1, bottom=Math.floor((this.height-Math.max(0,this.surface))*dpr);
      gl.scissor(0,0,Math.round(this.width*dpr),bottom);
      if(this.surface+93*this.size>=0)this.fx(2,this.shafts,0,70);
      if(this.surface+6*this.size>=0){this.fx(3);this.fx(4);}
      this.fx(5,this.motes,46,5);
    }finally{
      if(box?.length===4)gl.scissor(...box);
      if(!was)gl.disable(gl.SCISSOR_TEST);
    }
    return this.calls;
  }
  dispose(){
    this.terrainResources?.dispose();this.resources?.dispose();this.terrain=null;this.depths=null;
  }
}
