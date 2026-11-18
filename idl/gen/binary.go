package main

import "fmt"

func hasBinary(s *Definition) bool {
	for _, st := range s.Structs {
		for _, f := range st.Fields {
			if f.Type == "binary" {
				return true
			}
		}
	}
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if m.Result.Type == "binary" {
				return true
			}
			for _, f := range m.Args {
				if f.Type == "binary" {
					return true
				}
			}
		}
	}
	return false
}
func validateBinaryBackend(s *Definition, lang string) error {
	if hasBinary(s) && lang != "go" && lang != "cpp" && lang != "python" && lang != "rust" && lang != "javascript" && lang != "docs" && lang != "jsonschema" {
		return fmt.Errorf("%s binary generation is not implemented", lang)
	}
	return nil
}

const goBinary = `
func encodeBinary(value []byte) string {
 const alphabet="ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
 out:=make([]byte,0,((len(value)+2)/3)*4)
 for i:=0;i<len(value);i+=3 {
  n:=len(value)-i; v:=uint32(value[i])<<16
  if n>1 {v|=uint32(value[i+1])<<8};if n>2 {v|=uint32(value[i+2])}
  out=append(out,alphabet[v>>18],alphabet[(v>>12)&63])
  if n>1 {out=append(out,alphabet[(v>>6)&63])}else{out=append(out,'=')}
  if n>2 {out=append(out,alphabet[v&63])}else{out=append(out,'=')}
 }
 return string(out)
}
func(r *reader)binary()([]byte,error){
 text,err:=r.str();if err!=nil{return nil,err}
@SECRETTEXT@ if len(text)%4!=0{return nil,r.refuse("bad_binary")}
 out:=make([]byte,0,len(text)/4*3)
@SECRETBINARY@ for i:=0;i<len(text);i+=4{
  var v uint32; pad:=0
  for j:=0;j<4;j++{c:=text[i+j];digit:=-1
   switch{
   case c=='=':if j<2||i+4!=len(text){return nil,r.refuse("bad_binary")};pad++;digit=0
   case pad!=0:return nil,r.refuse("bad_binary")
   case c>='A'&&c<='Z':digit=int(c-'A')
   case c>='a'&&c<='z':digit=int(c-'a')+26
   case c>='0'&&c<='9':digit=int(c-'0')+52
   case c=='+':digit=62
   case c=='/':digit=63
   }
   if digit<0{return nil,r.refuse("bad_binary")};v=(v<<6)|uint32(digit)
  }
  if pad==1&&v&0xff!=0||pad==2&&v&0xffff!=0{return nil,r.refuse("bad_binary")}
  out=append(out,byte(v>>16));if pad<2{out=append(out,byte(v>>8))};if pad==0{out=append(out,byte(v))}
 }
 return out,nil
}
`
const cppBinary = `
inline std::string encode_binary(const std::vector<std::uint8_t>& value){
 const char* alphabet="ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
 std::string out;
 for(std::size_t i=0;i<value.size();i+=3){auto n=value.size()-i;std::uint32_t v=std::uint32_t(value[i])<<16;if(n>1)v|=std::uint32_t(value[i+1])<<8;if(n>2)v|=value[i+2];out+=alphabet[v>>18];out+=alphabet[(v>>12)&63];out+=n>1?alphabet[(v>>6)&63]:'=';out+=n>2?alphabet[v&63]:'=';}
 return out;
}
inline std::vector<std::uint8_t> decode_binary(const std::string& text){
 auto refuse=[](const char* word){throw Refusal(word,0);};
 const std::string alphabet="ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
 if(text.size()%4)refuse("bad_binary");
 std::vector<std::uint8_t> out;
 for(std::size_t i=0;i<text.size();i+=4){std::uint32_t v=0;int pad=0;
  for(int j=0;j<4;j++){auto c=text[i+j];std::size_t digit=0;
   if(c=='='){if(j<2||i+4!=text.size())refuse("bad_binary");pad++;}
   else{if(pad)refuse("bad_binary");digit=alphabet.find(c);if(digit==std::string::npos)refuse("bad_binary");}
   v=(v<<6)|static_cast<std::uint32_t>(digit);
  }
  out.push_back(static_cast<std::uint8_t>(v>>16));if(pad<2)out.push_back(static_cast<std::uint8_t>(v>>8));if(!pad)out.push_back(static_cast<std::uint8_t>(v));
 }
 if(encode_binary(out)!=text)refuse("bad_binary");
 return out;
}
`
const pyBinary = `
import base64
import binascii

def _encode_binary(value):
    if type(value) is not bytes:
        raise Refusal("wrong_type", 0)
    return base64.b64encode(value).decode("ascii")

def _decode_binary(text):
    def bad():
        raise _Reader(b"").refuse("bad_binary")
    try:
        result = base64.b64decode(text, validate=True)
    except (ValueError, binascii.Error):
        bad()
    if _encode_binary(result) != text: bad()
    return result
`

// JavaScript uses a portable Uint8Array carrier in both Node and browsers.
const jsBinary = `
function binaryPresent(value) {
  if (!(value instanceof Uint8Array)) throw new Refusal("wrong_type", 0);
  return value.length !== 0;
}
const BASE64 = new TextEncoder().encode("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/");
const BASE64_DIGIT = (() => { const t = new Int8Array(256).fill(-1); BASE64.forEach((c, i) => { t[c] = i; }); return t; })();
const ASCII = new TextDecoder("latin1");
function encodeBinary(value) {
  binaryPresent(value);
  const out = new Uint8Array(Math.ceil(value.length / 3) * 4);
  let o = 0, i = 0;
  for (const whole = value.length - value.length % 3; i < whole; i += 3) {
    const v = (value[i] << 16) | (value[i+1] << 8) | value[i+2];
    out[o++] = BASE64[v >>> 18]; out[o++] = BASE64[(v >>> 12) & 63]; out[o++] = BASE64[(v >>> 6) & 63]; out[o++] = BASE64[v & 63];
  }
  const left = value.length - i;
  if (left) {
    const v = (value[i] << 16) | (left > 1 ? value[i+1] << 8 : 0);
    out[o++] = BASE64[v >>> 18]; out[o++] = BASE64[(v >>> 12) & 63];
    out[o++] = left > 1 ? BASE64[(v >>> 6) & 63] : 61; out[o++] = 61;
  }
  return ASCII.decode(out);
}
function readBinary(r) {
  const text = r.string();
  const bad = () => { throw r.refuse("bad_binary"); };
  if (text.length % 4 !== 0) bad();
  const out = new Uint8Array(text.length / 4 * 3);
  let size = 0;
  for (let i = 0; i < text.length; i += 4) {
    let v = 0, pad = 0;
    for (let j = 0; j < 4; j++) {
      const c = text.charCodeAt(i+j); let digit = 0;
      if (c === 61) { if (j < 2 || i+4 !== text.length) bad(); pad++; }
      else { if (pad !== 0) bad(); digit = c < 256 ? BASE64_DIGIT[c] : -1; if (digit < 0) bad(); }
      v = (v << 6) | digit;
    }
    out[size++] = (v >>> 16) & 255;
    if (pad < 2) out[size++] = (v >>> 8) & 255;
    if (pad < 1) out[size++] = v & 255;
  }
  const result = out.slice(0, size);
  if (encodeBinary(result) !== text) bad();
  return result;
}
`
